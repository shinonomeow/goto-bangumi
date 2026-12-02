package model

import (
	"fmt"
	"path"
	"strconv"

	"gorm.io/gorm"
)

type MikanItem struct {
	ID            int    `json:"mikan_id" gorm:"primaryKey;comment:'Mikan ID'"`
	OfficialTitle string `json:"official_title" gorm:"default:'';comment:'番剧中文名'"`
	Season        int    `json:"season" gorm:"default:1;comment:'季度'"`
	PosterLink    string `json:"poster_link" gorm:"default:'';comment:'海报链接'"`
}

func (m MikanItem) String() string {
	return fmt.Sprintf(
		`MikanID: %d,
 OfficialTitle: %s,
 Season: %d,
 PosterLink: %s`, m.ID, m.OfficialTitle, m.Season, m.PosterLink)
}

func NewMikanItem() *MikanItem {
	return &MikanItem{
		Season: 1,
	}
}

type TmdbItem struct {
	ID            int     `json:"tmdb_id" gorm:"primaryKey;comment:'TMDB ID'"`
	Year          string  `json:"year" gorm:"default:'';comment:'番剧年份'"`
	OriginalTitle string  `json:"original_title" gorm:"default:'';comment:'番剧原名'"`
	AirDate       string  `json:"air_date" gorm:"default:'';comment:'首播日期'"`
	EpisodeCount  int     `json:"episode_count" gorm:"default:0;comment:'总集数'"`
	Title         string  `json:"title" gorm:"default:'';comment:'番剧名称'"`
	Season        int     `json:"season" gorm:"default:1;comment:'季度'"`
	PosterLink    string  `json:"poster_url" gorm:"default:'';comment:'海报链接'"`
	VoteAverage   float64 `json:"vote_average" gorm:"default:0;comment:'评分'"`
}

func (t TmdbItem) String() string {
	return fmt.Sprintf(
		`TmdbID: %d,
 Title: %s,
 Year: %s,
 OriginalTitle: %s,
 AirDate: %s,
 EpisodeCount: %d,
 Season: %d,
 PosterLink: %s,
 VoteAverage: %.2f`, t.ID, t.Title, t.Year, t.OriginalTitle, t.AirDate, t.EpisodeCount, t.Season, t.PosterLink, t.VoteAverage)
}

// EpisodeMetadata 用来存储番剧解析器的原始信息
// 是否要认为一个 EpisodeMetadata 可以对应多个 Bangumi?
type EpisodeMetadata struct {
	ID           uint   `gorm:"primaryKey;autoIncrement"`
	Title        string `gorm:"default:'';comment:'番剧名称'"`
	Season       int    `gorm:"default:1;comment:'季度'"`
	SeasonRaw    string `gorm:"default:'';comment:'季度原名'"`
	Episode      int    `gorm:"-;comment:'集数'"`
	EpisodeRaw   string `gorm:"-;comment:'原始集数文本'"`
	Sub          string `gorm:"default:'';comment:'字幕语言'"`
	SubType      string `gorm:"default:'';comment:'字幕类型'"`
	Group        string `gorm:"default:'';comment:'字幕组'"`
	Year         string `gorm:"-;comment:'年份'"`
	Resolution   string `gorm:"default:'';comment:'分辨率'"`
	Source       string `gorm:"default:'';comment:'来源'"`
	AudioInfo    string `gorm:"default:'';comment:'音频信息'"`
	VideoInfo    string `gorm:"default:'';comment:'视频信息'"`
	Version      int    `gorm:"-;comment:'版本信息'"`
	BangumiID    uint   `gorm:"index;comment:'关联的Bangumi ID'"`
	Collection   bool   `gorm:"-;comment:'是否为合集'"`
	EpisodeStart int    `gorm:"-;comment:'集数开始'"`
	EpisodeEnd   int    `gorm:"-;comment:'集数结束'"`
	Point5       bool   `gorm:"-;comment:'是否为0.5集'"`
}

// HasEpisode 判断是否解析出有效的单集集数（合集或未匹配集数时返回 false）
func (e EpisodeMetadata) HasEpisode() bool {
	return !e.Collection && (e.Episode > 0 || e.EpisodeRaw != "")
}

// Key 返回用于去重的唯一标识，包含除主键和外键外的所有持久化字段
func (e EpisodeMetadata) Key() string {
	return fmt.Sprintf("%s|%d|%s|%s|%s|%s|%s|%s|%s|%s",
		e.Title, e.Season, e.SeasonRaw, e.Sub, e.SubType,
		e.Group, e.Resolution, e.Source, e.AudioInfo, e.VideoInfo)
}

// String 式化输出
func (e EpisodeMetadata) String() string {
	return "Title: " + e.Title +
		", Season: " + strconv.Itoa(e.Season) +
		", Episode: " + strconv.Itoa(e.Episode) +
		", Collection: " + strconv.FormatBool(e.Collection) +
		", Version: " + strconv.Itoa(e.Version) +
		", EpisodeStart: " + strconv.Itoa(e.EpisodeStart) +
		", EpisodeEnd: " + strconv.Itoa(e.EpisodeEnd) +
		", Sub: " + e.Sub +
		", Group: " + e.Group +
		", Year: " + e.Year +
		", Resolution: " + e.Resolution +
		", Source: " + e.Source +
		", AudioInfo: " + e.AudioInfo +
		", VideoInfo: " + e.VideoInfo
}

// Bangumi 用于存储一些可配置的番剧信息
type Bangumi struct {
	ID            uint   `gorm:"primaryKey"`
	OfficialTitle string `json:"official_title" gorm:"default:'';comment:'番剧中文名'"`
	Year          string `json:"year" gorm:"default:'';comment:'番剧年份'"`
	Season        int    `json:"season" gorm:"default:1;comment:'番剧季度'"`

	// 外键关联（一对多关系）
	MikanID *int `json:"mikan_id" gorm:"index;comment:'关联的Mikan ID'"`
	TmdbID  *int `json:"tmdb_id" gorm:"index;comment:'关联的TMDB ID'"`

	// GORM 关联对象（用于预加载）
	// 一个 Bangumi 属于一个 MikanItem 和一个 TmdbItem
	// 使用指针类型表示"可能没有"，foreignKey 指向 Bangumi 的外键字段，references 指向关联表的主键字段
	MikanItem *MikanItem `gorm:"foreignKey:MikanID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	TmdbItem  *TmdbItem  `gorm:"foreignKey:TmdbID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	// 属于一个 RSSItem
	RSSLink string `json:"rss_link" gorm:"default:'';comment:'关联的RSS订阅链接'"`

	// has many关系，关联 BangumiParse
	EpisodeMetadata []EpisodeMetadata `gorm:"foreignKey:BangumiID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`

	EpsCollect    bool   `json:"eps_collect" gorm:"default:false;comment:'是否已收集'"`
	Offset        int    `json:"offset" gorm:"default:0;comment:'番剧偏移量'"`
	IncludeFilter string `json:"include_filter" gorm:"default:'';comment:'番剧包含过滤器'"`
	ExcludeFilter string `json:"exclude_filter" gorm:"default:'';comment:'番剧排除过滤器'"`
	Parse         string `json:"parser" gorm:"default:'tmdb';comment:'番剧解析器'"`
	PosterLink    string `json:"poster_link" gorm:"default:'';comment:'番剧海报链接'"`
	DeletedAt     gorm.DeletedAt `json:"-" gorm:"index"`
}

// NewBangumi 创建一个默认的 Bangumi 实例
func NewBangumi() *Bangumi {
	return &Bangumi{
		Season: 1,
		Parse:  "tmdb",
	}
}

// SavePath 返回番剧相对于下载器根目录的保存路径，格式为 OfficialTitle (Year)/Season N
func (b *Bangumi) SavePath() string {
	folder := b.OfficialTitle
	if b.Year != "" {
		folder += " (" + b.Year + ")"
	}
	season := "Season " + strconv.Itoa(b.Season)
	return path.Join(folder, season)
}

// 重新设计几个表来确定 bangumi 和 mikanid, tmdbid , bangumiid 的关系
// mikanid -> id, mikan_id,rss_link
// tmdbid -> id, tmdb_id,rss_link, 这个 id 要加个 #season
// bangumiid -> id, bangumi_id,rss_link
// 当解析到相同的, ID, 重建 ID
// bangumi 里面要保留的项: 前端要: title,year, seasion , group,  group_name,poster_link,parser,

// 流程如下:
// 1. 解析 rss, 先排除已经下载的 torrent , 这是通过 torrent 表来做的
// 2. 对于没有下载的 torrent, 通过 BangumiParse 的 Title 得到对应的 BangumiParse ID
// 3. 通过 BangumiParseMapping 得到对应的 BangumiUID
// 4. 通过 BangumiUID 得到对应的 BangumiInfo
// 5. 通过 BangumiInfo 对 Bangumi 表进行更新/创建

// 要是没有对应的 BangumiParse, 调用 raw_parser 解析, 得到 对应的 BangumiParse, 再通过 MikanParse(如果有 homepage) 解析得到 mikan_id, 通过 mikan_id map 去找 BangumiUID
// 要是没找到 再去调用 tmdb_parser 解析, 得到 tmdb_id, 通过 tmdb_id map 去找 BangumiUID
// 对于找到了 BangumiUID 的, 更新 BangumiParseMapping, 其中要是没找到 mikan_id 的更新 mikan_id,
// 没找到 tmdb_id 的就是新的番剧了, 更新 tmdb_id, mikan_id,  BangumiInfo和对应的 mapping
// 对于 tmdb ,我们要拿到所有的集数, 用以显示下载了多少集, 还差多少集
