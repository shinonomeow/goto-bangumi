package model

import (
	"cmp"
	"path"
	"strconv"
	"strings"
	"time"
)

// 外部元数据提供方标识。
const (
	ProviderMikan = "mikan"
	ProviderTMDB  = "tmdb"
	ProviderBgmTV = "bgmtv"
)

// 番剧连载放送状态标识。
const (
	BroadcastUnknown = ""
	BroadcastAiring  = "airing"
	BroadcastEnded   = "ended"
)

// WeekdayUnknown 表示尚未获知具体放送星期。
const WeekdayUnknown = -1

// UintPtr 返回 uint 值的指针，供可空外键赋值使用。
func UintPtr(v uint) *uint {
	if v == 0 {
		return nil
	}
	return &v
}

// ParseWeekday 从 YYYY-MM-DD 格式的首播日期推算放送星期（0=周日..6=周六），无法解析时返回 WeekdayUnknown。
func ParseWeekday(airDate string) int {
	airDate = strings.TrimSpace(airDate)
	if airDate == "" {
		return WeekdayUnknown
	}
	t, err := time.Parse(time.DateOnly, airDate)
	if err != nil {
		return WeekdayUnknown
	}
	return int(t.Weekday())
}

// Anime 客观“番剧季”主表模型（全库唯一实体，一行对应一部动画的某一季）。
// 展示与目录命名优先采用用户手动修改的 CustomTitle / CustomPoster，未设置时使用多源合成字段，
// 从而避免后台刷新外部数据源时覆盖用户的手工调整。
type Anime struct {
	ID              uint      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	Title           string    `gorm:"not null;default:'';index;column:title" json:"title"`
	CustomTitle     string    `gorm:"not null;default:'';column:custom_title" json:"custom_title,omitempty"`
	OriginalTitle   string    `gorm:"not null;default:'';column:original_title" json:"original_title"`
	Year            string    `gorm:"not null;default:'';column:year" json:"year"`
	Season          int       `gorm:"not null;default:1;column:season" json:"season"`
	PosterURL       string    `gorm:"not null;default:'';column:poster_url" json:"poster_url"`
	CustomPoster    string    `gorm:"not null;default:'';column:custom_poster" json:"custom_poster,omitempty"`
	TotalEpisodes   int       `gorm:"not null;default:0;column:total_episodes" json:"total_episodes"`
	AirDate         string    `gorm:"not null;default:'';column:air_date" json:"air_date"`
	Weekday         int       `gorm:"not null;default:-1;column:weekday" json:"weekday"`
	BroadcastStatus string    `gorm:"not null;default:'';column:broadcast_status" json:"broadcast_status"`
	Enabled         bool      `gorm:"not null;default:true;index;column:enabled" json:"enabled"`
	CreatedAt       time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`

	// 关联集合（按需 Preload）
	Sources       []AnimeSource  `gorm:"foreignKey:AnimeID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"sources,omitempty"`
	Subscriptions []Subscription `gorm:"foreignKey:AnimeID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"subscriptions,omitempty"`
	TitleMappings []TitleMapping `gorm:"foreignKey:AnimeID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"title_mappings,omitempty"`
	Episodes      []Episode      `gorm:"foreignKey:AnimeID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"episodes,omitempty"`
}

// TableName 指定 GORM 表名为 animes。
func (Anime) TableName() string {
	return "animes"
}

// NewAnime 创建一个默认启用的 Anime 实例。
func NewAnime() *Anime {
	return &Anime{
		Season:  1,
		Weekday: WeekdayUnknown,
		Enabled: true,
	}
}

// EffectiveTitle 返回生效的番剧展示/重命名标题（用户手改优先，否则回退多源合成标题）。
func (a *Anime) EffectiveTitle() string {
	if a == nil {
		return ""
	}
	return cmp.Or(strings.TrimSpace(a.CustomTitle), strings.TrimSpace(a.Title))
}

// EffectivePoster 返回生效的番剧海报地址（用户自定义优先，否则回退多源合成海报）。
func (a *Anime) EffectivePoster() string {
	if a == nil {
		return ""
	}
	return cmp.Or(strings.TrimSpace(a.CustomPoster), strings.TrimSpace(a.PosterURL))
}

// EffectiveSeason 返回生效季号（小于等于 0 时回退为第 1 季）。
func (a *Anime) EffectiveSeason() int {
	if a == nil || a.Season <= 0 {
		return 1
	}
	return a.Season
}

// SavePath 返回番剧相对于下载器根目录的默认保存路径，格式为 Title (Year)/Season N。
func (a *Anime) SavePath() string {
	if a == nil {
		return ""
	}
	folder := a.EffectiveTitle()
	if a.Year != "" {
		folder += " (" + a.Year + ")"
	}
	season := "Season " + strconv.Itoa(a.EffectiveSeason())
	return path.Join(folder, season)
}

// SourceByProvider 在已加载的 Sources 切片中查找指定 provider 的外部数据源快照。
func (a *Anime) SourceByProvider(provider string) *AnimeSource {
	if a == nil {
		return nil
	}
	for i := range a.Sources {
		if a.Sources[i].Provider == provider {
			return &a.Sources[i]
		}
	}
	return nil
}

// ApplySources 按权威优先级从关联的外部源快照重新合成客观档案字段（不触碰 CustomTitle / CustomPoster）：
//   - Title / PosterURL：Mikan（链接精确对应） > BgmTV > TMDB > 现有/兜底值
//   - Season / Year：TMDB > Mikan > BgmTV > 现有/兜底值 > 1
//   - OriginalTitle / TotalEpisodes / AirDate / BroadcastStatus：TMDB > BgmTV > 现有值
func (a *Anime) ApplySources(sources []AnimeSource, fallbackTitle string, fallbackSeason int, fallbackYear string) {
	if a == nil {
		return
	}
	var mikan, bgm, tmdb *AnimeSource
	for i := range sources {
		switch sources[i].Provider {
		case ProviderMikan:
			mikan = &sources[i]
		case ProviderBgmTV:
			bgm = &sources[i]
		case ProviderTMDB:
			tmdb = &sources[i]
		}
	}

	var mikanTitle, mikanPoster, mikanYear string
	var mikanSeason int
	if mikan != nil {
		mikanTitle = mikan.Title
		mikanPoster = mikan.PosterURL
		mikanYear = mikan.Year
		mikanSeason = mikan.Season
	}

	var bgmTitle, bgmOrigTitle, bgmPoster, bgmYear, bgmAirDate, bgmStatus string
	var bgmSeason, bgmEps int
	if bgm != nil {
		bgmTitle = bgm.Title
		bgmOrigTitle = bgm.OriginalTitle
		bgmPoster = bgm.PosterURL
		bgmYear = bgm.Year
		bgmSeason = bgm.Season
		bgmEps = bgm.EpisodeCount
		bgmAirDate = bgm.AirDate
		bgmStatus = bgm.BroadcastStatus
	}

	var tmdbTitle, tmdbOrigTitle, tmdbPoster, tmdbYear, tmdbAirDate, tmdbStatus string
	var tmdbSeason, tmdbEps int
	if tmdb != nil {
		tmdbTitle = tmdb.Title
		tmdbOrigTitle = tmdb.OriginalTitle
		tmdbPoster = tmdb.PosterURL
		tmdbYear = tmdb.Year
		tmdbSeason = tmdb.Season
		tmdbEps = tmdb.EpisodeCount
		tmdbAirDate = tmdb.AirDate
		tmdbStatus = tmdb.BroadcastStatus
	}

	a.Title = cmp.Or(mikanTitle, bgmTitle, tmdbTitle, a.Title, fallbackTitle)
	a.OriginalTitle = cmp.Or(tmdbOrigTitle, bgmOrigTitle, a.OriginalTitle)
	a.PosterURL = cmp.Or(mikanPoster, bgmPoster, tmdbPoster, a.PosterURL)
	a.Season = cmp.Or(tmdbSeason, mikanSeason, bgmSeason, fallbackSeason, a.Season, 1)
	a.Year = cmp.Or(tmdbYear, bgmYear, mikanYear, a.Year, fallbackYear)
	a.TotalEpisodes = cmp.Or(tmdbEps, bgmEps, a.TotalEpisodes)
	a.AirDate = cmp.Or(tmdbAirDate, bgmAirDate, a.AirDate)
	a.BroadcastStatus = cmp.Or(tmdbStatus, bgmStatus, a.BroadcastStatus)
	if w := ParseWeekday(a.AirDate); w != WeekdayUnknown {
		a.Weekday = w
	} else if a.Weekday < WeekdayUnknown || a.Weekday > 6 {
		a.Weekday = WeekdayUnknown
	}
}

// AnimeSource 统一外部数据源表模型（承载 TMDB / Mikan / Bangumi.tv 等站点原始快照）。
// 使用 UNIQUE(anime_id, provider) 保证同一番剧季每个站点至多一条快照，同时允许分割放送的上下半季
// （不同 Mikan ID 独立成两个 Anime）各自保存同一 TMDB (external_id, season) 快照而不产生唯一键冲突。
type AnimeSource struct {
	ID              uint      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	AnimeID         uint      `gorm:"not null;uniqueIndex:idx_anime_provider,priority:1;column:anime_id" json:"anime_id"`
	Provider        string    `gorm:"not null;uniqueIndex:idx_anime_provider,priority:2;index:idx_source_lookup,priority:1;column:provider" json:"provider"`
	ExternalID      string    `gorm:"not null;index:idx_source_lookup,priority:2;column:external_id" json:"external_id"`
	Season          int       `gorm:"not null;default:0;index:idx_source_lookup,priority:3;column:season" json:"season"`
	Title           string    `gorm:"not null;default:'';column:title" json:"title"`
	OriginalTitle   string    `gorm:"not null;default:'';column:original_title" json:"original_title"`
	PosterURL       string    `gorm:"not null;default:'';column:poster_url" json:"poster_url"`
	Year            string    `gorm:"not null;default:'';column:year" json:"year"`
	EpisodeCount    int       `gorm:"not null;default:0;column:episode_count" json:"episode_count"`
	AirDate         string    `gorm:"not null;default:'';column:air_date" json:"air_date"`
	BroadcastStatus string    `gorm:"not null;default:'';column:broadcast_status" json:"broadcast_status"`
	VoteAverage     float64   `gorm:"not null;default:0;column:vote_average" json:"vote_average"`
	SyncedAt        time.Time `gorm:"not null;column:synced_at" json:"synced_at"`
}

// TableName 指定 GORM 表名为 anime_sources。
func (AnimeSource) TableName() string {
	return "anime_sources"
}

// TitleMapping 种子标题识别缓存表模型（替代旧的 episode_metadata 子串匹配）。
// 通过内存解析出的 (norm_title, season, subgroup) 唯一键实现 O(1) 精确路由到 Anime。
type TitleMapping struct {
	ID        uint      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	AnimeID   uint      `gorm:"not null;index;column:anime_id" json:"anime_id"`
	NormTitle string    `gorm:"not null;uniqueIndex:idx_title_season_group,priority:1;index:idx_title_season,priority:1;column:norm_title" json:"norm_title"`
	RawTitle  string    `gorm:"not null;default:'';column:raw_title" json:"raw_title"`
	Season    int       `gorm:"not null;default:1;uniqueIndex:idx_title_season_group,priority:2;index:idx_title_season,priority:2;column:season" json:"season"`
	Subgroup  string    `gorm:"not null;default:'';uniqueIndex:idx_title_season_group,priority:3;column:subgroup" json:"subgroup"`
	Manual    bool      `gorm:"not null;default:false;column:manual" json:"manual"`
	CreatedAt time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
}

// TableName 指定 GORM 表名为 title_mappings。
func (TitleMapping) TableName() string {
	return "title_mappings"
}
