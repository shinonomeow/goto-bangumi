package parser

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

// TMDBInfo 表示从 TMDB API 解析出的单季番剧结构化元数据。
type TMDBInfo struct {
	ID              int
	Year            string
	OriginalTitle   string
	AirDate         string
	EpisodeCount    int
	Title           string
	Season          int
	PosterLink      string
	VoteAverage     float64
	BroadcastStatus string
}

// ToAnimeSource 将 TMDB 解析结果转换为统一的数据库外部源快照模型。
func (t *TMDBInfo) ToAnimeSource(syncedAt time.Time) model.AnimeSource {
	return model.AnimeSource{
		Provider:        model.ProviderTMDB,
		ExternalID:      strconv.Itoa(t.ID),
		Season:          t.Season,
		Title:           t.Title,
		OriginalTitle:   t.OriginalTitle,
		PosterURL:       t.PosterLink,
		Year:            t.Year,
		EpisodeCount:    t.EpisodeCount,
		AirDate:         t.AirDate,
		BroadcastStatus: t.BroadcastStatus,
		VoteAverage:     t.VoteAverage,
		SyncedAt:        syncedAt,
	}
}

const (
	// tmdbURL is the base URL for TMDB API
	tmdbURL = "https://api.themoviedb.org"

	// tmdbImgURL is the base URL for TMDB images
	tmdbImgURL = "https://image.tmdb.org/t/p/w780"
)

// Note: Using a public key is not recommended for production use.
var kData = [...]byte{
	0x68, 0x63, 0x6b, 0x68, 0x69, 0x6d, 0x3c, 0x63,
	0x6a, 0x38, 0x68, 0x6e, 0x68, 0x6c, 0x6d, 0x69,
	0x62, 0x6a, 0x3e, 0x6c, 0x6b, 0x6d, 0x6c, 0x39,
	0x63, 0x62, 0x3c, 0x6d, 0x6c, 0x6b, 0x63, 0x3c,
}

func fallbackK() string {
	b := make([]byte, len(kData))
	for i, v := range kData {
		b[i] = v ^ 0x5a
	}
	return string(b)
}

// tmdbLanguage 将语言简写映射为 TMDB API 语言代码，默认回退为 zh-CN
func tmdbLanguage(lang string) string {
	switch lang {
	case "jp":
		return "ja-JP"
	case "en":
		return "en-US"
	default:
		return "zh-CN"
	}
}

func mapTMDBBroadcastStatus(status string, inProduction bool) string {
	switch status {
	case "Ended", "Canceled":
		return model.BroadcastEnded
	case "Returning Series", "In Production":
		return model.BroadcastAiring
	default:
		if inProduction {
			return model.BroadcastAiring
		}
		return model.BroadcastUnknown
	}
}

// SearchURL 生成 TMDB 搜索 URL
func (p *Parser) SearchURL(keyword string) string {
	params := url.Values{
		"api_key":       {p.tmdbKey},
		"page":          {"1"},
		"query":         {keyword},
		"include_adult": {"false"},
	}
	// 使用当前 Parser 的 tmdbKey 作为 API Key
	return tmdbURL + "/3/search/tv?" + params.Encode()
}

// InfoURL 生成 TMDB 详情 URL
func (p *Parser) InfoURL(showID int, language string) string {
	params := url.Values{
		"api_key":  {p.tmdbKey},
		"language": {tmdbLanguage(language)},
	}
	return fmt.Sprintf("%s/3/tv/%d?%s", tmdbURL, showID, params.Encode())
}

// TMDBSearch searches for TV shows on TMDB by keyword
func (p *Parser) TMDBSearch(ctx context.Context, keyword string) ([]ShowInfo, error) {
	reqURL := p.SearchURL(keyword)
	slog.Debug("[TMDB] Searching TV shows", "keyword", keyword, "url", reqURL)

	var searchResult SearchResult
	if err := p.httpClient().GetJSON(ctx, reqURL, &searchResult); err != nil {
		return nil, err
	}

	slog.Debug("[TMDB] Search completed", "results_count", len(searchResult.Results))
	return searchResult.Results, nil
}

// TMDBInfo fetches detailed information for a specific TV show
func (p *Parser) TMDBInfo(ctx context.Context, id int, language string) (*TVShow, error) {
	reqURL := p.InfoURL(id, language)
	slog.Debug("[TMDB] Fetching TV show info", "id", id, "language", language)

	var tvShow TVShow
	if err := p.httpClient().GetJSON(ctx, reqURL, &tvShow); err != nil {
		return nil, err
	}

	slog.Debug("[TMDB] TV show info fetched", "name", tvShow.Name, "seasons", len(tvShow.Seasons))
	return &tvShow, nil
}

// IsAnimation checks if a show is an animation based on genre IDs
// Genre ID 16 represents Animation in TMDB
func IsAnimation(genreIDs []int) bool {
	return slices.Contains(genreIDs, 16)
}

// GetSeason 获取最新的已播季度
func GetSeason(seasons []SeasonTMDB) SeasonTMDB {
	currentTime := time.Now()
	var best, fallback SeasonTMDB
	var hasBest, hasFallback bool

	for _, s := range seasons {
		if s.SeasonNumber <= 0 {
			continue
		}
		if !hasFallback {
			fallback = s
			hasFallback = true
		}
		if s.AirDate == "" {
			continue
		}
		airDate, err := time.Parse(time.DateOnly, s.AirDate)
		if err != nil {
			continue
		}
		// 只考虑已经播出的季度 , 有一些确定播出的季度 AirDate 也会有时间,不能加入这种
		if airDate.Before(currentTime) && (!hasBest || s.AirDate > best.AirDate) {
			best = s
			hasBest = true
		}
	}
	if hasBest {
		return best
	}
	// 不知道为什么会这样, 对没有有效的处理一下
	return fallback
}

// FindAnimation 从搜索结果中按 first_air_date 找出最新的一部动画
func FindAnimation(contents []ShowInfo) *ShowInfo {
	var best *ShowInfo
	for i := range contents {
		if !IsAnimation(contents[i].GenreIDs) {
			continue
		}
		if best == nil || contents[i].FirstAirDate > best.FirstAirDate {
			best = &contents[i]
		}
	}
	return best
}

// ParseTMDB searches and parses TMDB information for a bangumi
func (p *Parser) ParseTMDB(ctx context.Context, title string, language string) (*TMDBInfo, error) {
	slog.Debug("[TMDB] Starting TMDB parser", "title", title, "language", language)

	// First search attempt
	contents, err := p.TMDBSearch(ctx, title)
	if err != nil {
		// 401（API key 无效）已由 network 标记为 ErrConfig，网络问题标记为 ErrTransient，直接透传
		return nil, fmt.Errorf("TMDB search %q: %w", title, err)
	}

	// 尝试去掉空格再搜索一次
	if len(contents) == 0 {
		if titleNoSpaces := strings.ReplaceAll(title, " ", ""); titleNoSpaces != title {
			slog.Debug("[TMDB] No results found, retrying without spaces")
			contents, err = p.TMDBSearch(ctx, titleNoSpaces)
			if err != nil {
				return nil, fmt.Errorf("TMDB search %q: %w", titleNoSpaces, err)
			}
		}
	}

	// Still no results, return ErrNotFound
	if len(contents) == 0 {
		return nil, apperrors.Mark(fmt.Errorf("no TMDB results found for title: %s", title), apperrors.ErrNotFound)
	}

	// 只对搜索结果中的动画进行处理
	// 不用考虑新的还没发布的问题, tmdb 没有的不应该会有种子
	content := FindAnimation(contents)
	if content == nil {
		return nil, apperrors.Mark(fmt.Errorf("no animation found in TMDB results for title: %s", title), apperrors.ErrNotFound)
	}

	slog.Debug("[TMDB] Animation found", "name", content.Name, "id", content.ID)

	// 对找到的动画获取详细信息
	tvShow, err := p.TMDBInfo(ctx, content.ID, language)
	if err != nil {
		return nil, fmt.Errorf("failed to get TV show info: %w", err)
	}

	// 用最后一个季度作为当前季度
	lastSeason := GetSeason(tvShow.Seasons)

	// 不以季度的年份为准， 因为tmdb 是以最先播出的时间为准
	seasonTime, err := time.Parse(time.DateOnly, content.FirstAirDate)
	var year string
	if err != nil {
		year = strconv.Itoa(time.Now().Year())
	} else {
		year = strconv.Itoa(seasonTime.Year())
	}

	// 构造海报链接（优先当前季海报，缺失时回退剧集主海报，均为空时留空）
	var posterLink string
	if posterPath := cmp.Or(lastSeason.PosterPath, tvShow.PosterPath); posterPath != "" {
		posterLink = tmdbImgURL + posterPath
	}

	return &TMDBInfo{
		ID:              tvShow.ID,
		Year:            year,
		OriginalTitle:   tvShow.OriginalName,
		AirDate:         lastSeason.AirDate,
		EpisodeCount:    lastSeason.EpisodeCount,
		Title:           tvShow.Name,
		Season:          lastSeason.SeasonNumber,
		PosterLink:      posterLink,
		VoteAverage:     tvShow.VoteAverage,
		BroadcastStatus: mapTMDBBroadcastStatus(tvShow.Status, tvShow.InProduction),
	}, nil
}
