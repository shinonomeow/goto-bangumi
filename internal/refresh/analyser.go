package refresh

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
)

// bangumiSources 聚合各数据源的原始解析结果，各自独立可为 nil，最后统一按权威规则归并。
type bangumiSources struct {
	meta  *model.EpisodeMetadata // 本地种子标题解析（必有，用于集数信息与最终兜底）
	mikan *model.MikanItem       // Mikan 解析结果（种子与链接一一对应，更准，但新番早期可能尚未收录）
	tmdb  *model.TmdbItem        // TMDB 解析结果（季度/年份更规范且早期通常已建档）
}

// fetchMikan 解析种子关联的 Mikan 页面；无 homepage 或未收录/解析失败时降级返回 (nil, nil)，
// 遇到暂时性错误/配置错误/ctx 取消时返回错误中止本次解析。
func fetchMikan(ctx context.Context, torrent *model.Torrent) (*model.MikanItem, error) {
	if torrent.Homepage == "" {
		// 就算是 mikan 的种子, 也不一定有 homepage
		return nil, nil
	}
	// 对于有 homepage 的, 默认进行一遍解析, 链接一一对应能拿到更准确的官方标题并辅助后续 TMDB 查询
	mikanInfo, err := parser.NewMikanParser().Parse(ctx, torrent.Homepage)
	if err != nil {
		// 暂时性错误/取消直接返回, 不做后面的解析, 下轮再试; 未收录(ErrNotFound)或页面解析失败则降级继续
		if abortAnalyse(err) {
			return nil, fmt.Errorf("mikan 解析: %w", err)
		}
		slog.Debug("[fetchMikan] mikan 解析失败，降级继续", "种子名称", torrent.Name, "error", err)
		return nil, nil
	}
	return mikanInfo, nil
}

// fetchTMDB 通过标题查询 TMDB 元数据；未找到或解析失败时降级返回 (nil, nil)，
// 遇到暂时性错误/配置错误(如 API key 无效)/ctx 取消时返回错误中止本次解析。
func fetchTMDB(ctx context.Context, title, torrentName string) (*model.TmdbItem, error) {
	tmdbInfo, err := parser.NewTMDBParse().TMDBParse(ctx, title, "zh")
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

// toBangumi 按各数据源的权威优先级归并生成最终 Bangumi：
//   - OfficialTitle / PosterLink：Mikan（链接精确对应） > TMDB > 本地解析
//   - Season / Year：始终以 TMDB 为准，缺失时依次回退 Mikan > 本地解析 > 默认 1
func (s bangumiSources) toBangumi(rssLink string) *model.Bangumi {
	var mikanTitle, mikanPoster string
	var mikanSeason int
	if s.mikan != nil {
		mikanTitle = s.mikan.OfficialTitle
		mikanPoster = s.mikan.PosterLink
		mikanSeason = s.mikan.Season
	}

	var tmdbTitle, tmdbPoster, tmdbYear string
	var tmdbSeason int
	if s.tmdb != nil {
		tmdbTitle = s.tmdb.Title
		tmdbPoster = s.tmdb.PosterLink
		tmdbYear = s.tmdb.Year
		tmdbSeason = s.tmdb.Season
	}

	bangumi := model.NewBangumi()
	// 只有在 Mikan 没有解析到标题的情况下才使用 TMDB 的标题与封面，最终兜底本地解析标题
	bangumi.OfficialTitle = cmp.Or(mikanTitle, tmdbTitle, s.meta.Title)
	bangumi.PosterLink = cmp.Or(mikanPoster, tmdbPoster)
	// 总是以 TMDB 的季度为准，缺失时回退到 Mikan / 本地解析 / 默认季度 1
	bangumi.Season = cmp.Or(tmdbSeason, mikanSeason, s.meta.Season, 1)
	bangumi.Year = tmdbYear

	bangumi.MikanItem = s.mikan
	bangumi.TmdbItem = s.tmdb
	bangumi.IncludeFilter = strings.Join(parser.ParserConfig.Include, ",")
	bangumi.ExcludeFilter = strings.Join(parser.ParserConfig.Filter, ",")
	bangumi.RSSLink = rssLink
	bangumi.EpisodeMetadata = append(bangumi.EpisodeMetadata, *s.meta)
	return bangumi
}

// FilterTorrent 通过bangumi信息判断torrent是否符合要求
func FilterTorrent(torrent *model.Torrent,include string,exclude string) bool {
	// 排除过滤
	// var exclude, include string
	// exclude = bangumi.ExcludeFilter
	// include = bangumi.IncludeFilter
	// 排除过滤：将逗号分隔的规则用 | 连接成正则表达式
	if exclude != "" {
		excludePattern := strings.ReplaceAll(exclude, ",", "|")
		re, err := regexp.Compile(excludePattern)
		if err != nil {
			slog.Warn("[FilterTorrent] 排除过滤正则表达式编译失败", "正则", excludePattern, "error", err)
		} else if re.MatchString(torrent.Name) {
			slog.Debug("[FilterTorrent] 过滤种子", "种子名称", torrent.Name, "匹配正则", excludePattern)
			return false
		}
	}
	// 包含过滤：将逗号分隔的规则用 | 连接成正则表达式
	if include != "" {
		includePattern := strings.ReplaceAll(include, ",", "|")
		re, err := regexp.Compile(includePattern)
		if err != nil {
			slog.Warn("[FilterTorrent] 包含过滤正则表达式编译失败", "正则", includePattern, "error", err)
		} else if re.MatchString(torrent.Name) {
			slog.Debug("[FilterTorrent] 通过包含过滤", "种子名称", torrent.Name, "匹配正则", includePattern)
			return true
		}
		return false
	}
	slog.Debug("[FilterTorrent] 通过", "种子名称", torrent.Name)
	return true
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

// TorrentToBangumi 从 torrent 解析出 bangumi 信息，只会返回 abortAnalyse 判定为需要中止的错误；
// 外部数据源（Mikan / TMDB）未收录或页面解析失败时会在各自 fetch 阶段降级，最终至少以本地解析结果兜底。
func TorrentToBangumi(ctx context.Context, torrent *model.Torrent, rssLink string) (*model.Bangumi, error) {
	src := bangumiSources{
		meta: parser.ParseTitle(torrent.Name),
	}

	// 1. 先查 Mikan：种子与链接一一对应，更准确；新番早期未收录时降级为 nil
	mikan, err := fetchMikan(ctx, torrent)
	if err != nil {
		return nil, err
	}
	src.mikan = mikan

	// 2. 再查 TMDB（TODO: 后续可在此按配置扩展 Bangumi.tv 解析）：
	// 优先使用 Mikan 解析到的标题提高命中率，否则回退使用种子本地解析标题
	queryTitle := src.meta.Title
	if src.mikan != nil && src.mikan.OfficialTitle != "" {
		queryTitle = src.mikan.OfficialTitle
	}
	tmdb, err := fetchTMDB(ctx, queryTitle, torrent.Name)
	if err != nil {
		return nil, err
	}
	src.tmdb = tmdb

	// 3. 按各数据源权威优先级归并；若外部源均未命中，则自动以 src.meta 兜底构造 bangumi
	return src.toBangumi(rssLink), nil
}

func (r *Refresher) createBangumi(ctx context.Context, torrent *model.Torrent, rssItem *model.RSSItem) {
	bangumi, err := TorrentToBangumi(ctx, torrent, rssItem.Link)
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
