package refresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

// 流程为: 取种子列表 -> 对比数据库中已有的种子 -> 返回新增的种子 -> 检查是否有对应的番剧信息
// -> 如果有 调用 filter, 返回符合条件的种子并交由 TorrentEnqueuer 统一入库与调度下载
// -> 如果没有, 先过一下基础 filter, 然后调用解析创建番剧

// TorrentEnqueuer 抽象新种子的入队能力，解耦 refresh 与具体流水线实现。
type TorrentEnqueuer interface {
	Enqueue(ctx context.Context, torrent *model.Torrent) (bool, error)
}

// Refresher 封装了刷新操作所需的数据库、解析器与 RSS 客户端依赖，
// 并按 RSS 链接维度提供防重入互斥，避免定时刷新与手动刷新并发撞车。
type Refresher struct {
	db     *database.DB
	parser *parser.Parser
	rss    *rss.Client

	lockMu   sync.Mutex
	urlLocks map[string]*sync.Mutex
}

// New 创建 Refresher 实例；p 为 nil 时默认使用 parser.Default()，rssClient 由调用方显式注入
func New(db *database.DB, p *parser.Parser, rssClient *rss.Client) *Refresher {
	return &Refresher{
		db:       db,
		parser:   p,
		rss:      rssClient,
		urlLocks: make(map[string]*sync.Mutex),
	}
}

func (r *Refresher) lockRSS(url string) func() {
	r.lockMu.Lock()
	if r.urlLocks == nil {
		r.urlLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := r.urlLocks[url]
	if !ok {
		mu = &sync.Mutex{}
		r.urlLocks[url] = mu
	}
	r.lockMu.Unlock()

	mu.Lock()
	return mu.Unlock
}

func (r *Refresher) bangumiParser() *parser.Parser {
	if r.parser != nil {
		return r.parser
	}
	return parser.Default()
}

func rssItemsToTorrents(items []rss.Item) []*model.Torrent {
	torrents := make([]*model.Torrent, 0, len(items))
	for _, item := range items {
		var homepage string
		if item.Mikan != nil {
			homepage = item.Mikan.Homepage
		}
		torrents = append(torrents, &model.Torrent{
			Name:     item.Title,
			Link:     item.TorrentURL,
			Homepage: homepage,
		})
	}
	return torrents
}

func (r *Refresher) getTorrents(ctx context.Context, url string) []*model.Torrent {
	feed, err := r.rss.Fetch(ctx, url)
	if err != nil {
		slog.Error("[getTorrents]从 RSS 获取种子列表失败", "URL", url, "error", err)
		return nil
	}
	torrents := rssItemsToTorrents(feed.Items)
	slog.Debug("[getTorrents]从 RSS 获取种子列表", "URL", url, "数量", len(torrents))
	newTorrents, err := r.db.Torrent.CheckNew(ctx, torrents)
	if err != nil {
		slog.Error("[getTorrents]检查新种子失败", "URL", url, "error", err)
		return nil
	}
	return newTorrents
}

// RefreshAll 依次刷新数据库中所有启用的 RSS 源。
// gap > 0 时在相邻 RSS 源之间等待指定间隔以降低短时间请求压力（支持 ctx 取消及时打断）。
func (r *Refresher) RefreshAll(ctx context.Context, enqueuer TorrentEnqueuer, gap time.Duration) error {
	rssList, err := r.db.RSS.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("[refresh] 获取活跃 RSS 列表失败: %w", err)
	}

	slog.Debug("[refresh] 开始刷新活跃 RSS", "数量", len(rssList))
	for i, item := range rssList {
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.Debug("[refresh] 刷新 RSS 源", "名称", item.Name, "URL", item.Link)
		// 先发现新番再入队下载（同一 RSS 源与手动刷新自动互斥）
		r.RefreshFeed(ctx, item, enqueuer)

		if gap > 0 && i < len(rssList)-1 {
			if err := ctx.Err(); err != nil {
				return err
			}
			timer := time.NewTimer(gap)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	slog.Debug("[refresh] RSS 刷新完成")
	return nil
}

// RefreshFeed 串行执行单个 RSS 源的新番发现与新种子入队（同 URL 自动互斥防重入）。
func (r *Refresher) RefreshFeed(ctx context.Context, rssItem *model.RSSItem, enqueuer TorrentEnqueuer) {
	if rssItem == nil {
		return
	}
	unlock := r.lockRSS(rssItem.Link)
	defer unlock()

	r.FindNewBangumi(ctx, rssItem)
	if ctx.Err() != nil {
		return
	}
	r.RefreshRSS(ctx, rssItem.Link, enqueuer)
}

// FindNewBangumi 从 rss 里面看看有没有新的番剧
func (r *Refresher) FindNewBangumi(ctx context.Context, rssItem *model.RSSItem) {
	slog.Info("[FindNewBangumi]检查 RSS 是否有新的番剧", "RSS 名称", rssItem.Name)
	feed, err := r.rss.Fetch(ctx, rssItem.Link)
	if err != nil {
		slog.Error("[FindNewBangumi]从 RSS 获取种子列表失败", "RSS 名称", rssItem.Name, "error", err)
		return
	}
	torrents := rssItemsToTorrents(feed.Items)
	for _, t := range torrents {
		// 突然想起来, possess title 后,名字会和 torrent 里面的差很多,这时就会导致不停的创建
		// 这就是之前 AB 会导致不停的创建的原因, 现在已经解决了
		// 解决方案是在解析 RSS 条目时就对标题做规范化处理
		_, err := r.db.Bangumi.GetByParseTitle(ctx, t.Name)
		// 没有找到, 说明是新的番剧
		// 先过一下基础 filter
		if err != nil && errors.Is(err, apperrors.ErrNotFound) {
			slog.Debug("[FindNewBangumi]没有找到番剧信息，可能是新的番剧", "种子名称", t.Name, "error", err)
			if parser.FilterTorrent(t, rssItem.IncludeFilter, rssItem.ExcludeFilter) {
				// 要进行一个去重, 一些torrent 是没必要都解析的
				// 进行 metaparser 解析
				slog.Info("[FindNewBangumi]发现新的番剧", "种子名称", t.Name)
				r.createBangumi(ctx, t, rssItem)
			}
		}
	}
}

func (r *Refresher) createBangumi(ctx context.Context, torrent *model.Torrent, rssItem *model.RSSItem) {
	bangumi, err := r.bangumiParser().TorrentToBangumi(ctx, torrent, rssItem.Link)
	if err != nil {
		if errors.Is(err, apperrors.ErrConfig) {
			slog.Error("[createBangumi] 配置有误，跳过该番剧的添加，请检查配置", "种子名称", torrent.Name, "error", err)
		} else {
			slog.Warn("[createBangumi] 暂时性错误，跳过该番剧的添加，下轮刷新重试", "种子名称", torrent.Name, "error", err)
		}
		return
	}
	// 对 mikan 部份错误进行处理

	if bangumi != nil {
		slog.Debug("createBangumi", "名称", bangumi.OfficialTitle)
		// if torrent.Homepage != "" && bangumi.MikanItem == nil {
		// 	// 这里对应 mikan 未添加的情况, 一般出现在季度初
		// 	// TODO: 没想好怎么处理, 先放着
		// }
		// 对 bangumi 进行处理，要看看有没有相同的 bangumi 项
		// 有相同的就只更新metadata
		if err := r.db.Bangumi.Create(bangumi); err != nil {
			slog.Error("[createBangumi] 创建番剧失败", "种子名称", torrent.Name, "error", err)
		}
	}
}

// RefreshRSS 拉取指定 RSS 的新增种子，按关联番剧规则过滤后交给 enqueuer 统一入库与调度。
func (r *Refresher) RefreshRSS(ctx context.Context, url string, enqueuer TorrentEnqueuer) {
	slog.Info("[RefreshRSS]刷新 RSS", "URL", url)
	torrents := r.getTorrents(ctx, url)
	slog.Debug("[RefreshRSS]获取种子列表", "数量", len(torrents))
	for _, t := range torrents {
		if ctx.Err() != nil {
			return
		}
		metaData, err := r.db.Bangumi.GetByParseTitle(ctx, t.Name)
		slog.Debug("[RefreshRSS]检查番剧信息", "种子名称", t.Name, "error", err)
		if err != nil {
			continue
		}
		if parser.FilterTorrent(t, metaData.IncludeFilter, metaData.ExcludeFilter) {
			t.BangumiID = metaData.ID
			t.Bangumi = metaData
			if enqueuer != nil {
				if _, err := enqueuer.Enqueue(ctx, t); err != nil {
					slog.Error("[RefreshRSS] 种子入队失败", "种子名称", t.Name, "error", err)
				}
			} else if err := r.db.Torrent.Create(ctx, t); err != nil {
				slog.Error("[RefreshRSS] 保存种子失败", "种子名称", t.Name, "error", err)
			}
		}
	}
}
