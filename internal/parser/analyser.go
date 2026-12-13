package parser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rss"
)

// AnalyseInput 描述种子元数据多源聚合解析的输入信息（兼容通用种子、Mikan 详情页与 AniBT 扩展标签）。
type AnalyseInput struct {
	Name       string    // 种子或条目标题
	Homepage   string    // Mikan 单集详情页地址（可选）
	BgmID      string    // 站点扩展直接给出的 Bangumi.tv Subject ID（如 AniBT bgmId，可选）
	AnimeTitle string    // 站点扩展直接给出的番剧中文标题（如 AniBT animeTitle，可选）
	Subgroup   string    // 站点扩展直接给出的字幕组名称（可选）
	Meta       TitleMeta // 已解析的本地标题元数据（零值时由 Analyse 自动调用 ParseTitle 解析）
}

// AnalyseInputFromRSS 从单条 RSS 条目构造多源解析输入（自动提取 Mikan Homepage 与 AniBT 扩展标签）。
func AnalyseInputFromRSS(item rss.Item) AnalyseInput {
	in := AnalyseInput{
		Name: item.Title,
	}
	if item.Mikan != nil {
		in.Homepage = item.Mikan.Homepage
	}
	if item.AniBT != nil {
		in.BgmID = item.AniBT.BgmID
		in.AnimeTitle = item.AniBT.AnimeTitle
		in.Subgroup = item.AniBT.GroupName
	}
	return in
}

// AnalyseResult 汇总单颗种子的本地标题解析与合成后的番剧季档案（附带外部源快照与默认过滤规则）。
type AnalyseResult struct {
	Meta          TitleMeta
	Anime         *model.Anime
	IncludeFilter string
	ExcludeFilter string
}

// animeSources 聚合各数据源的原始解析结果，最后统一按权威规则归并。
type animeSources struct {
	meta  TitleMeta  // 本地种子标题解析（用于集数信息与最终兜底）
	mikan *MikanInfo // Mikan 解析结果（种子与链接一一对应，更准，但新番早期可能尚未收录）
	bgmtv *bgmStub   // 站点自带的 Bangumi.tv 原始标识与标题（如 AniBT XML）
	tmdb  *TMDBInfo  // TMDB 解析结果（季度/年份/总集数更规范且早期通常已建档）
}

type bgmStub struct {
	ID    string
	Title string
}

// fetchMikan 解析种子关联的 Mikan 页面；无 homepage 或未收录/解析失败时降级返回 (nil, nil)，
// 遇到暂时性错误/配置错误/ctx 取消时返回错误中止本次解析。
func (p *Parser) fetchMikan(ctx context.Context, homepage, torrentName string) (*MikanInfo, error) {
	if homepage == "" {
		// 就算是 mikan 的种子, 也不一定有 homepage
		return nil, nil
	}
	// 对于有 homepage 的, 默认进行一遍解析, 链接一一对应能拿到更准确的官方标题并辅助后续 TMDB 查询
	mikanInfo, err := p.ParseMikan(ctx, homepage)
	if err != nil {
		// 暂时性错误/取消直接返回, 不做后面的解析, 下轮再试; 未收录(ErrNotFound)或页面解析失败则降级继续
		if abortAnalyse(err) {
			return nil, fmt.Errorf("mikan 解析: %w", err)
		}
		slog.Debug("[fetchMikan] mikan 解析失败，降级继续", "种子名称", torrentName, "error", err)
		return nil, nil
	}
	return mikanInfo, nil
}

// fetchTMDB 通过标题查询 TMDB 元数据；未找到或解析失败时降级返回 (nil, nil)，
// 遇到暂时性错误/配置错误(如 API key 无效)/ctx 取消时返回错误中止本次解析。
func (p *Parser) fetchTMDB(ctx context.Context, title, torrentName string) (*TMDBInfo, error) {
	if strings.TrimSpace(title) == "" {
		return nil, nil
	}
	tmdbInfo, err := p.ParseTMDB(ctx, title, "zh")
	if err != nil {
		// 暂时性错误下轮重试; TMDB API key 无效(ErrConfig)要暴露给用户, 不能静默降级
		if abortAnalyse(err) {
			return nil, fmt.Errorf("tmdb 解析: %w", err)
		}
		slog.Debug("[fetchTMDB] TMDB 解析失败，降级继续", "种子名称", torrentName, "查询标题", title, "error", err)
		return nil, nil
	}
	return tmdbInfo, nil
}

// toAnimeResult 按各数据源的权威优先级归并生成最终 Anime 档案及关联的 AnimeSource 快照：
//   - Title / PosterURL：Mikan（链接精确对应） > BgmTV > TMDB > 本地解析
//   - Season / Year：始终以 TMDB 为准，缺失时依次回退 Mikan > 本地解析 > 默认 1
func (s animeSources) toAnimeResult(syncedAt time.Time, includeFilter, excludeFilter string) AnalyseResult {
	var sources []model.AnimeSource
	if s.mikan != nil && s.mikan.ID > 0 {
		sources = append(sources, s.mikan.ToAnimeSource(syncedAt))
	}
	if s.bgmtv != nil && s.bgmtv.ID != "" {
		sources = append(sources, model.AnimeSource{
			Provider:   model.ProviderBgmTV,
			ExternalID: s.bgmtv.ID,
			Title:      s.bgmtv.Title,
			SyncedAt:   syncedAt,
		})
	}
	if s.tmdb != nil && s.tmdb.ID > 0 {
		sources = append(sources, s.tmdb.ToAnimeSource(syncedAt))
	}

	anime := model.NewAnime()
	anime.ApplySources(sources, s.meta.Title, s.meta.Season, s.meta.Year)
	anime.Sources = sources

	return AnalyseResult{
		Meta:          s.meta,
		Anime:         anime,
		IncludeFilter: includeFilter,
		ExcludeFilter: excludeFilter,
	}
}

// FilterTitle 通过包含/排除正则规则判断种子标题是否符合要求。
func FilterTitle(name, include, exclude string) bool {
	// 排除过滤：将逗号分隔的规则用 | 连接成正则表达式
	if exclude != "" {
		excludePattern := strings.ReplaceAll(exclude, ",", "|")
		re, err := regexp.Compile(excludePattern)
		if err != nil {
			slog.Warn("[FilterTitle] 排除过滤正则表达式编译失败", "正则", excludePattern, "error", err)
		} else if re.MatchString(name) {
			slog.Debug("[FilterTitle] 过滤种子", "种子名称", name, "匹配正则", excludePattern)
			return false
		}
	}
	// 包含过滤：将逗号分隔的规则用 | 连接成正则表达式
	if include != "" {
		includePattern := strings.ReplaceAll(include, ",", "|")
		re, err := regexp.Compile(includePattern)
		if err != nil {
			slog.Warn("[FilterTitle] 包含过滤正则表达式编译失败", "正则", includePattern, "error", err)
		} else if re.MatchString(name) {
			slog.Debug("[FilterTitle] 通过包含过滤", "种子名称", name, "匹配正则", includePattern)
			return true
		}
		return false
	}
	slog.Debug("[FilterTitle] 通过", "种子名称", name)
	return true
}

// FilterTorrent 通过包含/排除正则规则判断 torrent 是否符合要求。
func FilterTorrent(torrent *model.Torrent, include, exclude string) bool {
	if torrent == nil {
		return false
	}
	return FilterTitle(torrent.Name, include, exclude)
}

// abortAnalyse 判断元数据解析错误是否应中止本次番剧创建（而不是降级为标题解析结果）：
//   - 暂时性错误（apperrors.IsRetryable）：下轮刷新再试，避免用降级结果入库
//   - 配置错误（apperrors.ErrConfig，如 TMDB API key 无效）：需要暴露给用户修正
//   - ctx 取消/超时：直接退出
func abortAnalyse(err error) bool {
	return apperrors.IsRetryable(err) ||
		errors.Is(err, apperrors.ErrConfig) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// Analyse 对输入种子执行本地标题解析与多外部数据源（Mikan / BgmTV / TMDB）聚合解析；
// 只会返回 abortAnalyse 判定为需要中止的错误，外部数据源未收录或页面解析失败时在各自阶段降级，最终至少以本地解析结果兜底。
func (p *Parser) Analyse(ctx context.Context, in AnalyseInput) (AnalyseResult, error) {
	meta := in.Meta
	if meta == (TitleMeta{}) {
		meta = ParseTitle(in.Name)
		meta.Group = cmp.Or(strings.TrimSpace(in.Subgroup), meta.Group)
		meta.Title = cmp.Or(strings.TrimSpace(in.AnimeTitle), meta.Title)
	}

	src := animeSources{
		meta: meta,
	}
	if bgmID := strings.TrimSpace(in.BgmID); bgmID != "" {
		src.bgmtv = &bgmStub{
			ID:    bgmID,
			Title: strings.TrimSpace(in.AnimeTitle),
		}
	}

	// 1. 先查 Mikan：种子与链接一一对应，更准确；新番早期未收录时降级为 nil
	mikan, err := p.fetchMikan(ctx, in.Homepage, in.Name)
	if err != nil {
		return AnalyseResult{}, err
	}
	src.mikan = mikan

	// 2. 再查 TMDB：优先使用 Mikan / 站点提供的标准中文名提高命中率，否则回退使用种子本地解析标题
	var mikanTitle string
	if src.mikan != nil {
		mikanTitle = src.mikan.OfficialTitle
	}
	queryTitle := cmp.Or(mikanTitle, strings.TrimSpace(in.AnimeTitle), src.meta.Title)
	tmdb, err := p.fetchTMDB(ctx, queryTitle, in.Name)
	if err != nil {
		return AnalyseResult{}, err
	}
	src.tmdb = tmdb

	// 3. 按各数据源权威优先级归并；若外部源均未命中，则自动以 src.meta 兜底构造 Anime
	return src.toAnimeResult(time.Now(), p.include, p.exclude), nil
}
