package refresh

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

// 单轮刷新流程：
// 拉取 RSS 并记录抓取状态 -> 批量排除数据库中已存在的种子 link -> 对新增种子做内存标题解析
// -> 优先按外部强 ID (如 BgmID) 或 title_mappings 缓存 O(1) 定位 Anime；未命中时先过 RSS 粗过滤再调多源解析创建/归并 Anime
// -> 检查 Anime 总开关（已禁用整番直接静默跳过，绝不重复建番）
// -> 按 (anime_id, subgroup) 获取或自动派生字幕组追番规则 Subscription（不锁字幕组，支持多组并存）
// -> 检查规则开关与正则过滤，计算叠加规则 Offset 后的标准集数，交由 TorrentEnqueuer 入库调度下载。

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

// New 创建 Refresher 实例；p 为 nil 时默认使用 parser.Default()，rssClient 由调用方显式注入。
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

// RefreshFeed 单遍串行执行指定 RSS 源的新番发现、字幕组规则匹配与新种子入队（同 URL 自动互斥防重入）。
func (r *Refresher) RefreshFeed(ctx context.Context, feed *model.RSSFeed, enqueuer TorrentEnqueuer) {
	if feed == nil || strings.TrimSpace(feed.URL) == "" {
		return
	}
	unlock := r.lockRSS(feed.URL)
	defer unlock()

	slog.Info("[refresh] 刷新 RSS 源", "名称", feed.Name, "URL", feed.URL)
	parsed, err := r.rss.Fetch(ctx, feed.URL)
	now := time.Now()
	if err != nil {
		slog.Error("[refresh] 拉取 RSS 失败", "名称", feed.Name, "URL", feed.URL, "error", err)
		if ctx.Err() == nil && feed.ID > 0 {
			_ = r.db.RSS.UpdateFetchStatus(ctx, feed.ID, now, err.Error())
		}
		return
	}
	if feed.ID > 0 {
		_ = r.db.RSS.UpdateFetchStatus(ctx, feed.ID, now, "")
	}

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
	links := make([]string, 0, len(items))
	for _, it := range items {
		if it.TorrentURL != "" {
			links = append(links, it.TorrentURL)
		}
	}
	existing, err := r.db.Torrent.FindByLinks(ctx, links)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(items))
	out := make([]rss.Item, 0, len(items))
	for _, it := range items {
		if it.TorrentURL == "" {
			continue
		}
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
	var homepage, bgmID, siteTitle, siteGroup, siteResolution string
	if item.Mikan != nil {
		homepage = item.Mikan.Homepage
	}
	if item.AniBT != nil {
		bgmID = strings.TrimSpace(item.AniBT.BgmID)
		siteTitle = strings.TrimSpace(item.AniBT.AnimeTitle)
		siteGroup = strings.TrimSpace(item.AniBT.GroupName)
		siteResolution = strings.TrimSpace(item.AniBT.Resolution)
	}

	meta := enrichTitleMeta(parser.ParseTitle(item.Title), item.AniBT)
	parsedSeason := meta.EffectiveSeason()

	// 1. 尝试零网络请求快速定位已有 Anime（先查外部强 ID，再查 title_mappings 唯一索引）
	anime := r.lookupExistingAnime(ctx, bgmID, meta.Title, siteTitle, parsedSeason, meta.Group)

	// 2. 未命中已有 Anime -> 先过 RSS 源级粗过滤，通过后再请求外部多源解析并归并落库
	if anime == nil {
		if !parser.FilterTitle(item.Title, feed.IncludeFilter, feed.ExcludeFilter) {
			return
		}
		slog.Info("[refresh] 发现新番剧候选，开始解析元数据", "种子名称", item.Title)
		resolved, err := r.analyseAndSaveAnime(ctx, item.Title, homepage, bgmID, siteTitle, siteGroup, siteResolution, meta)
		if err != nil || resolved == nil {
			return
		}
		anime = resolved
	} else {
		// 命中了已有 Anime，顺手补齐当前 (norm_title, season, subgroup) 精确映射以便下次直达
		if norm := parser.NormalizeTitle(meta.Title); norm != "" {
			_ = r.db.Anime.UpsertTitleMapping(ctx, &model.TitleMapping{
				AnimeID:   anime.ID,
				NormTitle: norm,
				RawTitle:  meta.Title,
				Season:    parsedSeason,
				Subgroup:  meta.Group,
			})
		}
	}

	// 3. 检查番剧季总开关：被用户禁用的番剧直接静默跳过（不派生新字幕组规则、不入队）
	if !anime.Enabled {
		slog.Debug("[refresh] 番剧已被禁用，跳过种子", "番剧", anime.EffectiveTitle(), "种子", item.Title)
		return
	}

	// 4. RSS 级粗过滤对已存在番剧的新种子同样生效
	if !parser.FilterTitle(item.Title, feed.IncludeFilter, feed.ExcludeFilter) {
		return
	}

	// 5. 获取或自动创建对应字幕组的追番规则（不锁字幕组，允许同番挂载多个字幕组规则）
	defInclude, defExclude := r.bangumiParser().DefaultFilters()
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
	torrent := buildTorrentFromItem(item, homepage, meta, anime, sub, feed.ID)
	if enqueuer != nil {
		if _, err := enqueuer.Enqueue(ctx, torrent); err != nil {
			slog.Error("[refresh] 种子入队失败", "种子名称", torrent.Name, "error", err)
		}
	} else if err := r.db.Torrent.Create(ctx, torrent); err != nil {
		slog.Error("[refresh] 保存种子失败", "种子名称", torrent.Name, "error", err)
	}
}

func (r *Refresher) lookupExistingAnime(ctx context.Context, bgmID, parsedTitle, siteTitle string, season int, subgroup string) *model.Anime {
	if bgmID != "" {
		if a, err := r.db.Anime.ResolveBySource(ctx, model.ProviderBgmTV, bgmID, 0); err == nil && a != nil {
			return a
		}
	}
	if norm := parser.NormalizeTitle(parsedTitle); norm != "" {
		if a, err := r.db.Anime.ResolveByTitleMapping(ctx, norm, season, subgroup); err == nil && a != nil {
			return a
		}
	}
	if normSite := parser.NormalizeTitle(siteTitle); normSite != "" && normSite != parser.NormalizeTitle(parsedTitle) {
		if a, err := r.db.Anime.ResolveByTitleMapping(ctx, normSite, season, subgroup); err == nil && a != nil {
			return a
		}
	}
	return nil
}

func (r *Refresher) analyseAndSaveAnime(
	ctx context.Context,
	torrentName, homepage, bgmID, siteTitle, siteGroup, siteResolution string,
	meta *parser.TitleMeta,
) (*model.Anime, error) {
	res, err := r.bangumiParser().Analyse(ctx, parser.AnalyseInput{
		Name:       torrentName,
		Homepage:   homepage,
		BgmID:      bgmID,
		AnimeTitle: siteTitle,
		Subgroup:   cmp.Or(siteGroup, meta.Group),
	})
	if err != nil {
		if errors.Is(err, apperrors.ErrConfig) {
			slog.Error("[refresh] 元数据解析配置有误，跳过添加，请检查配置", "种子名称", torrentName, "error", err)
		} else {
			slog.Warn("[refresh] 元数据解析遇到暂时性错误，下轮刷新重试", "种子名称", torrentName, "error", err)
		}
		return nil, err
	}
	if res == nil || res.Anime == nil {
		return nil, nil
	}

	group := cmp.Or(meta.Group, siteGroup)
	var mappings []model.TitleMapping
	addMapping := func(raw string, season int) {
		norm := parser.NormalizeTitle(raw)
		if norm == "" {
			return
		}
		if season <= 0 {
			season = 1
		}
		mappings = append(mappings, model.TitleMapping{
			NormTitle: norm,
			RawTitle:  strings.TrimSpace(raw),
			Season:    season,
			Subgroup:  group,
		})
	}
	addMapping(meta.Title, meta.EffectiveSeason())
	addMapping(siteTitle, meta.EffectiveSeason())
	addMapping(res.Anime.Title, res.Anime.EffectiveSeason())
	res.Anime.TitleMappings = mappings

	_ = siteResolution
	saved, err := r.db.Anime.CreateOrMerge(ctx, res.Anime)
	if err != nil {
		slog.Error("[refresh] 保存番剧档案失败", "种子名称", torrentName, "error", err)
		return nil, err
	}
	return saved, nil
}

func enrichTitleMeta(meta *parser.TitleMeta, anibt *rss.AniBTItem) *parser.TitleMeta {
	if meta == nil {
		meta = &parser.TitleMeta{Season: 1, Version: 1}
	}
	if anibt == nil {
		return meta
	}
	if meta.Group == "" && anibt.GroupName != "" {
		meta.Group = strings.TrimSpace(anibt.GroupName)
	}
	if meta.Resolution == "" && anibt.Resolution != "" {
		meta.Resolution = strings.TrimSpace(anibt.Resolution)
	}
	if meta.Title == "" && anibt.AnimeTitle != "" {
		meta.Title = strings.TrimSpace(anibt.AnimeTitle)
	}
	if meta.Episode == 0 && anibt.Episode != "" {
		if ep, err := strconv.Atoi(strings.TrimSpace(anibt.Episode)); err == nil && ep > 0 {
			meta.Episode = ep
		}
	}
	if meta.Version <= 1 && strings.HasPrefix(strings.ToLower(anibt.Version), "v") {
		if v, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(anibt.Version), "v")); err == nil && v > 1 {
			meta.Version = v
		}
	}
	return meta
}

func buildTorrentFromItem(
	item rss.Item,
	homepage string,
	meta *parser.TitleMeta,
	anime *model.Anime,
	sub *model.Subscription,
	rssID uint,
) *model.Torrent {
	offset := 0
	var subID *uint
	if sub != nil {
		offset = sub.Offset
		subID = model.UintPtr(sub.ID)
	}

	rawEp := meta.Episode
	stdEp := 0
	var epEnd *int
	if meta.Collection {
		if meta.EpisodeStart > 0 {
			rawEp = meta.EpisodeStart
			stdEp = max(meta.EpisodeStart+offset, 0)
		}
		if meta.EpisodeEnd > 0 {
			end := max(meta.EpisodeEnd+offset, 0)
			epEnd = &end
		}
	} else if meta.Episode > 0 {
		stdEp = max(meta.Episode+offset, 0)
	}

	return &model.Torrent{
		Link:           item.TorrentURL,
		AnimeID:        model.UintPtr(anime.ID),
		SubscriptionID: subID,
		RSSID:          model.UintPtr(rssID),
		Name:           item.Title,
		Homepage:       homepage,
		Subgroup:       meta.Group,
		Resolution:     meta.Resolution,
		RawEpisode:     rawEp,
		Episode:        stdEp,
		EpisodeEnd:     epEnd,
		IsSpecial:      meta.Point5,
		Version:        meta.EffectiveVersion(),
		Status:         model.TorrentPending,
		Anime:          anime,
		Subscription:   sub,
	}
}
