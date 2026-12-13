package refresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

// 单轮刷新流程：
// 拉取 RSS 并记录抓取状态 -> 批量排除数据库中已存在的种子 link -> 先过 RSS 源级粗过滤，再做内存标题解析
// -> 优先按外部强 ID (如 BgmID) 或 title_mappings 缓存 O(1) 定位 Anime；未命中时调多源解析创建/归并 Anime
// -> 检查 Anime 总开关（已禁用整番直接静默跳过，绝不重复建番）
// -> 按 (anime_id, subgroup) 获取或自动派生字幕组追番规则 Subscription（不锁字幕组，支持多组并存）
// -> 检查规则开关与正则过滤，计算叠加规则 Offset 后的标准集数，交由 TorrentEnqueuer 入库调度下载。

// TorrentEnqueuer 抽象新种子的入队能力，解耦 refresh 与具体流水线实现。
type TorrentEnqueuer interface {
	Enqueue(ctx context.Context, torrent *model.Torrent) (bool, error)
}

// Refresher 封装了刷新操作所需的数据库、解析器与 RSS 客户端依赖。
type Refresher struct {
	db     *database.DB
	parser *parser.Parser
	rss    *rss.Client
}

// New 创建 Refresher 实例；p 为 nil 时默认使用 parser.Default()，rssClient 由调用方显式注入。
func New(db *database.DB, p *parser.Parser, rssClient *rss.Client) *Refresher {
	if p == nil {
		p = parser.Default()
	}
	return &Refresher{
		db:     db,
		parser: p,
		rss:    rssClient,
	}
}

// RefreshAll 依次刷新数据库中所有启用的 RSS 源（按站点限流统一由底层 network.Client 控制）。
func (r *Refresher) RefreshAll(ctx context.Context, enqueuer TorrentEnqueuer) error {
	rssList, err := r.db.RSS.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("[refresh] 获取活跃 RSS 列表失败: %w", err)
	}

	slog.Debug("[refresh] 开始刷新活跃 RSS", "数量", len(rssList))
	for _, feed := range rssList {
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.Debug("[refresh] 刷新 RSS 源", "名称", feed.Name, "URL", feed.URL)
		r.RefreshFeed(ctx, feed, enqueuer)
	}
	slog.Debug("[refresh] RSS 刷新完成")
	return nil
}

// RefreshFeed 单遍串行执行指定 RSS 源的新番发现、字幕组规则匹配与新种子入队。
func (r *Refresher) RefreshFeed(ctx context.Context, feed *model.RSSFeed, enqueuer TorrentEnqueuer) {
	if feed == nil || strings.TrimSpace(feed.URL) == "" {
		return
	}

	slog.Info("[refresh] 刷新 RSS 源", "名称", feed.Name, "URL", feed.URL)
	parsed, err := r.rss.Fetch(ctx, feed.URL)
	now := time.Now()
	if err != nil {
		slog.Error("[refresh] 拉取 RSS 失败", "名称", feed.Name, "URL", feed.URL, "error", err)
		if ctx.Err() == nil {
			_ = r.db.RSS.UpdateFetchStatus(ctx, feed.ID, now, err.Error())
		}
		return
	}
	_ = r.db.RSS.UpdateFetchStatus(ctx, feed.ID, now, "")

	newItems, err := r.filterNewRSSItems(ctx, parsed.Items)
	if err != nil {
		slog.Error("[refresh] 批量检查新种子失败", "URL", feed.URL, "error", err)
		return
	}
	slog.Debug("[refresh] 筛出未入库新种子", "URL", feed.URL, "总条目", len(parsed.Items), "新增", len(newItems))
	if len(newItems) == 0 {
		return
	}

	for _, item := range newItems {
		if ctx.Err() != nil {
			return
		}
		r.processNewItem(ctx, feed, item, enqueuer)
	}
}

func (r *Refresher) filterNewRSSItems(ctx context.Context, items []rss.Item) ([]rss.Item, error) {
	if len(items) == 0 {
		return nil, nil
	}
	links := make([]string, len(items))
	for i, it := range items {
		links[i] = it.TorrentURL
	}
	existing, err := r.db.Torrent.FindByLinks(ctx, links)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(items))
	out := make([]rss.Item, 0, len(items))
	for _, it := range items {
		if _, ok := existing[it.TorrentURL]; ok {
			continue
		}
		if _, dup := seen[it.TorrentURL]; dup {
			continue
		}
		seen[it.TorrentURL] = struct{}{}
		out = append(out, it)
	}
	return out, nil
}

func (r *Refresher) processNewItem(ctx context.Context, feed *model.RSSFeed, item rss.Item, enqueuer TorrentEnqueuer) {
	// 1. 先过 RSS 源级粗过滤，被排除的种子无需解析标题、查库或建番
	if !parser.FilterTitle(item.Title, feed.IncludeFilter, feed.ExcludeFilter) {
		return
	}

	var homepage, bgmID string
	if item.Mikan != nil {
		homepage = item.Mikan.Homepage
	}
	if item.AniBT != nil {
		bgmID = item.AniBT.BgmID
	}

	// 先解析本地标题，再用 AniBT 结构化字段优先覆盖
	rawMeta := parser.ParseTitle(item.Title)
	meta := parser.EnrichAniBT(rawMeta, item.AniBT)
	parsedSeason := meta.EffectiveSeason()

	// 2. 尝试零网络请求快速定位已有 Anime（先查外部强 ID，再查 title_mappings 唯一索引）
	anime := r.lookupExistingAnime(ctx, bgmID, meta.Title, rawMeta.Title, parsedSeason, meta.Group)

	// 3. 未命中已有 Anime -> 请求外部多源解析并归并落库；已命中则顺手补齐精确路由映射
	if anime == nil {
		slog.Info("[refresh] 发现新番剧候选，开始解析元数据", "种子名称", item.Title)
		resolved, err := r.analyseAndSaveAnime(ctx, item, rawMeta.Title, meta)
		if err != nil {
			return
		}
		anime = resolved
	} else if norm := parser.NormalizeTitle(meta.Title); norm != "" {
		_ = r.db.Anime.UpsertTitleMapping(ctx, &model.TitleMapping{
			AnimeID:   anime.ID,
			NormTitle: norm,
			RawTitle:  meta.Title,
			Season:    parsedSeason,
			Subgroup:  meta.Group,
		})
	}

	// 4. 检查番剧季总开关：被用户禁用的番剧直接静默跳过（不派生新字幕组规则、不入队）
	if !anime.Enabled {
		slog.Debug("[refresh] 番剧已被禁用，跳过种子", "番剧", anime.EffectiveTitle(), "种子", item.Title)
		return
	}

	// 5. 获取或自动创建对应字幕组的追番规则（不锁字幕组，允许同番挂载多个字幕组规则）
	defInclude, defExclude := r.parser.DefaultFilters()
	sub, _, err := r.db.Subscription.GetOrCreate(ctx, &model.Subscription{
		AnimeID:       anime.ID,
		RSSID:         model.UintPtr(feed.ID),
		Subgroup:      meta.Group,
		IncludeFilter: defInclude,
		ExcludeFilter: defExclude,
		Enabled:       true,
		Resolution:    meta.Resolution,
		Subtitle:      meta.Sub,
		SourceTag:     meta.Source,
	})
	if err != nil {
		slog.Error("[refresh] 获取或创建追番规则失败", "番剧", anime.EffectiveTitle(), "字幕组", meta.Group, "error", err)
		return
	}
	if !sub.Enabled {
		slog.Debug("[refresh] 字幕组规则已停用，跳过种子", "番剧", anime.EffectiveTitle(), "字幕组", sub.Subgroup, "种子", item.Title)
		return
	}
	if !parser.FilterTitle(item.Title, sub.IncludeFilter, sub.ExcludeFilter) {
		return
	}

	// 6. 计算应用规则 Offset 后的标准集数并提交入队
	torrent := parser.BuildTorrent(item.TorrentURL, item.Title, homepage, meta, anime, sub, model.UintPtr(feed.ID))
	if _, err := enqueuer.Enqueue(ctx, torrent); err != nil {
		slog.Error("[refresh] 种子入队失败", "种子名称", torrent.Name, "error", err)
	}
}

func (r *Refresher) lookupExistingAnime(ctx context.Context, bgmID, primaryTitle, fallbackTitle string, season int, subgroup string) *model.Anime {
	if bgmID != "" {
		if a, err := r.db.Anime.ResolveBySource(ctx, model.ProviderBgmTV, bgmID, 0); err == nil && a != nil {
			return a
		}
	}
	normPrimary := parser.NormalizeTitle(primaryTitle)
	if normPrimary != "" {
		if a, err := r.db.Anime.ResolveByTitleMapping(ctx, normPrimary, season, subgroup); err == nil && a != nil {
			return a
		}
	}
	if normFallback := parser.NormalizeTitle(fallbackTitle); normFallback != "" && normFallback != normPrimary {
		if a, err := r.db.Anime.ResolveByTitleMapping(ctx, normFallback, season, subgroup); err == nil && a != nil {
			return a
		}
	}
	return nil
}

func (r *Refresher) analyseAndSaveAnime(
	ctx context.Context,
	item rss.Item,
	rawTitle string,
	meta parser.TitleMeta,
) (*model.Anime, error) {
	in := parser.AnalyseInputFromRSS(item)
	in.Subgroup = meta.Group
	in.Meta = meta

	res, err := r.parser.Analyse(ctx, in)
	if err != nil {
		if errors.Is(err, apperrors.ErrConfig) {
			slog.Error("[refresh] 元数据解析配置有误，跳过添加，请检查配置", "种子名称", item.Title, "error", err)
		} else {
			slog.Warn("[refresh] 元数据解析遇到暂时性错误，下轮刷新重试", "种子名称", item.Title, "error", err)
		}
		return nil, err
	}

	var mappings []model.TitleMapping
	addMapping := func(raw string, season int) {
		norm := parser.NormalizeTitle(raw)
		if norm == "" {
			return
		}
		mappings = append(mappings, model.TitleMapping{
			NormTitle: norm,
			RawTitle:  strings.TrimSpace(raw),
			Season:    season,
			Subgroup:  meta.Group,
		})
	}
	addMapping(meta.Title, meta.EffectiveSeason())
	addMapping(rawTitle, meta.EffectiveSeason())
	addMapping(res.Anime.Title, res.Anime.EffectiveSeason())
	res.Anime.TitleMappings = mappings

	saved, err := r.db.Anime.CreateOrMerge(ctx, res.Anime)
	if err != nil {
		slog.Error("[refresh] 保存番剧档案失败", "种子名称", item.Title, "error", err)
		return nil, err
	}
	return saved, nil
}
