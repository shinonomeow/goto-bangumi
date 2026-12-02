package refresh

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
)

func OfficialTitleParse(ctx context.Context, torrent *model.Torrent) (*model.Bangumi, error) {
	bangumi := model.NewBangumi()
	if torrent.Homepage != "" {
		// 对于有 homepage 的, 默认进行一遍解析, 用以得到更准确的标题
		// 就算是 mikan 的, 也不一定有 homepage
		mikanParse := parser.NewMikanParser()
		mikanInfo, err := mikanParse.Parse(ctx, torrent.Homepage)
		// 这里要看看是网络问题还是解析问题, 不过感觉有 homepage ，那就一定是网络问题
		// 不过也可能是 mikan 还没有收录
		if err == nil {
			bangumi.OfficialTitle = mikanInfo.OfficialTitle
			bangumi.PosterLink = mikanInfo.PosterLink
			bangumi.MikanItem = mikanInfo
			bangumi.Season = mikanInfo.Season
		} else {
			// 暂时性错误/取消直接返回, 不做后面的解析, 下轮再试; 未收录(ErrNotFound)或页面解析失败则降级到 TMDB
			if abortAnalyse(err) {
				return nil, err
			}
			slog.Debug("[OfficialTitleParse] mikan 解析失败，降级到 TMDB", "种子名称", torrent.Name, "error", err)
		}
	}
	if bangumi.Parse == "bangumi" {
		// Bangumi 解析, 没有做
	} else {
		tmdbParse := parser.NewTMDBParse()
		var title string
		if bangumi.OfficialTitle != "" {
			// 优先使用 mikan 解析到的标题
			title = bangumi.OfficialTitle
		} else {
			// 否则使用种子标题
			title = parser.ParseTitle(torrent.Name).Title
		}

		tmdbInfo, err := tmdbParse.TMDBParse(ctx, title, "zh")
		// 暂时性错误下轮重试; TMDB API key 无效(ErrConfig)要暴露给用户, 不能静默降级
		if err != nil && abortAnalyse(err) {
			return nil, err
		}
		// 当 tmdb 也没有找到信息的时候，如果 mikan 也没有找到， 报错
		if err != nil {
			if bangumi.OfficialTitle == "" {
				return nil, err
			}
			return bangumi, err
		}
		// 只有在没有解析到标题的情况下才使用 tmdb 的结果
		if bangumi.OfficialTitle == "" {
			bangumi.OfficialTitle = tmdbInfo.Title
			bangumi.PosterLink = tmdbInfo.PosterLink
		}
		// 总是以 tmdb 的季度为准
		bangumi.Season = tmdbInfo.Season
		bangumi.Year = tmdbInfo.Year
		bangumi.TmdbItem = tmdbInfo
	}
	return bangumi, nil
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

// TorrentToBangumi 从 torrent 解析出 bangumi 信息,只会返回 abortAnalyse 判定为需要中止的错误
func TorrentToBangumi(ctx context.Context, torrent *model.Torrent, rssLink string) (*model.Bangumi, error) {
	bangumi, err := OfficialTitleParse(ctx, torrent)
	metaInfo := parser.ParseTitle(torrent.Name)
	// 为空在两种可能
	// 1. torrent 的名字不太对, 当torrent 名字不对而没法解析的时候, 要显示bangumi
	// 2. 网络的问题 , 这会导致永远无法出来这个番剧,这是不对的
	// TODO: 后面会有一些合并， 现在先放着
	// bangumi, err = OfficialTitleParse(torrent)
	// 对于暂时性错误/配置错误/取消, 不添加
	if err != nil && abortAnalyse(err) {
		return nil, err
	}
	// 解析错误主要是 tmdb 没有找到对应的番剧
	// mikan 能解析成功的话,这里不会是 nil
	// 对于解析错误, 以 metaInfo 构造 bangumi
	if bangumi == nil {
		bangumi = model.NewBangumi()
		bangumi.OfficialTitle = metaInfo.Title
		bangumi.Season = metaInfo.Season
	}

	bangumi.IncludeFilter = strings.Join(parser.ParserConfig.Include, ",")
	bangumi.ExcludeFilter = strings.Join(parser.ParserConfig.Filter, ",")
	bangumi.RSSLink = rssLink
	bangumi.EpisodeMetadata = append(bangumi.EpisodeMetadata, *metaInfo)
	return bangumi, nil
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
