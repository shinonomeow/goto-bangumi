// Package parser 封装动漫标题基础解析（基于 github.com/shinonomeow/AniTitleParser），
// 并额外提供 TMDB、Mikan 及本地路径解析功能，TODO: bangumi 解析未做
package parser

import (
	"cmp"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rss"

	anititleparser "github.com/shinonomeow/AniTitleParser"
)

// defaultPatchDir 用户自定义标题解析补丁目录（写死，不通过配置文件控制）
const defaultPatchDir = "./config/patches"

var titleRules atomic.Pointer[anititleparser.Rules]

func init() {
	titleRules.Store(anititleparser.DefaultRules())
}

// TitleMeta 表示从种子或视频文件名中解析出的纯内存结构化元数据（完全脱离数据库 GORM 标签）。
type TitleMeta struct {
	Title        string // 番剧名称
	Season       int    // 季度（默认 1）
	SeasonRaw    string // 原始季度文本
	Episode      int    // 单集集数
	EpisodeRaw   string // 原始集数文本
	Sub          string // 字幕语言（如 CHS, CHT）
	SubType      string // 字幕类型
	Group        string // 字幕组名称
	Year         string // 年份
	Resolution   string // 分辨率
	Source       string // 片源来源（如 WEB-DL, Baha）
	AudioInfo    string // 音频编码信息
	VideoInfo    string // 视频编码信息
	Version      int    // 版本号（默认 1，v2 为 2）
	Collection   bool   // 是否为合集
	EpisodeStart int    // 合集起始集数
	EpisodeEnd   int    // 合集结束集数
	Point5       bool   // 是否为 0.5 特别篇
}

// HasEpisode 判断是否解析出有效的单集集数（合集或未匹配集数时返回 false）。
func (m TitleMeta) HasEpisode() bool {
	return !m.Collection && (m.Episode > 0 || m.EpisodeRaw != "")
}

// EffectiveSeason 返回生效季号（未解析出明确季号时默认为 1）。
func (m TitleMeta) EffectiveSeason() int {
	if m.Season <= 0 {
		return 1
	}
	return m.Season
}

// EffectiveVersion 返回生效发布版本号（小于等于 0 时默认为 1）。
func (m TitleMeta) EffectiveVersion() int {
	if m.Version <= 0 {
		return 1
	}
	return m.Version
}

// String 格式化输出解析出的元数据摘要。
func (m TitleMeta) String() string {
	return "Title: " + m.Title +
		", Season: " + strconv.Itoa(m.Season) +
		", Episode: " + strconv.Itoa(m.Episode) +
		", Collection: " + strconv.FormatBool(m.Collection) +
		", Version: " + strconv.Itoa(m.Version) +
		", EpisodeStart: " + strconv.Itoa(m.EpisodeStart) +
		", EpisodeEnd: " + strconv.Itoa(m.EpisodeEnd) +
		", Sub: " + m.Sub +
		", Group: " + m.Group +
		", Year: " + m.Year +
		", Resolution: " + m.Resolution +
		", Source: " + m.Source +
		", AudioInfo: " + m.AudioInfo +
		", VideoInfo: " + m.VideoInfo
}

// NormalizeTitle 将标题标准化为用于 title_mappings 精确索引匹配的规范形式（统一小写并折叠空白字符）。
func NormalizeTitle(title string) string {
	return strings.Join(strings.Fields(strings.ToLower(title)), " ")
}

// loadTitleRules 从指定目录加载叠加补丁规则；目录不存在或加载失败时回退默认规则
func loadTitleRules(dir string) *anititleparser.Rules {
	rules, err := anititleparser.LoadRulesDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			slog.Debug("[parser] 未找到自定义补丁目录，使用内置默认规则", "dir", dir)
		} else {
			slog.Warn("[parser] 加载自定义补丁规则失败，回退内置默认规则", "dir", dir, "error", err)
		}
		return anititleparser.DefaultRules()
	}
	slog.Info("[parser] 已加载自定义补丁规则", "dir", dir)
	return rules
}

// InitTitleRules 从固定补丁目录加载标题解析规则
func InitTitleRules() {
	titleRules.Store(loadTitleRules(defaultPatchDir))
}

// ParseTitle 使用 AniTitleParser 解析视频/种子标题，并转换为纯内存 TitleMeta。
func ParseTitle(title string) TitleMeta {
	return toTitleMeta(anititleparser.NewWithRules(titleRules.Load()).Parse(title))
}

// EnrichAniBT 用 AniBT 结构化扩展字段优先覆盖本地标题解析结果，缺失或无效项保留本地解析值。
func EnrichAniBT(meta TitleMeta, anibt *rss.AniBTItem) TitleMeta {
	if anibt == nil {
		return meta
	}
	meta.Group = cmp.Or(anibt.GroupName, meta.Group)
	meta.Resolution = cmp.Or(anibt.Resolution, meta.Resolution)
	meta.Title = cmp.Or(anibt.AnimeTitle, meta.Title)
	if !meta.Collection && anibt.Episode != "" {
		if ep, err := strconv.Atoi(anibt.Episode); err == nil && ep > 0 {
			meta.Episode = ep
		}
	}
	if vStr, ok := strings.CutPrefix(strings.ToLower(anibt.Version), "v"); ok {
		if v, err := strconv.Atoi(vStr); err == nil && v > 0 {
			meta.Version = v
		}
	}
	return meta
}

// BuildTorrent 基于解析出的标题元数据、关联番剧与追番规则构造待入队的 Torrent 模型，
// 统一处理单集/合集集数偏移（Offset）、版本号兜底与外键绑定。
func BuildTorrent(
	link, name, homepage string,
	meta TitleMeta,
	anime *model.Anime,
	sub *model.Subscription,
	rssID *uint,
) *model.Torrent {
	var animeID, subID *uint
	if anime != nil {
		animeID = model.UintPtr(anime.ID)
	}
	offset := 0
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
		Link:           link,
		AnimeID:        animeID,
		SubscriptionID: subID,
		RSSID:          rssID,
		Name:           name,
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

// toTitleMeta 将上游 anititleparser.Metadata 映射为项目内部纯内存 TitleMeta。
func toTitleMeta(m *anititleparser.Metadata) TitleMeta {
	if m == nil {
		return TitleMeta{}
	}

	year := ""
	if m.Year > 0 {
		year = strconv.Itoa(m.Year)
	}

	return TitleMeta{
		Title:        m.Title,
		Season:       m.Season,
		SeasonRaw:    m.SeasonRaw,
		Episode:      m.Episode,
		EpisodeRaw:   m.EpisodeRaw,
		Sub:          m.Sub(),
		SubType:      m.SubType,
		Group:        m.Group(),
		Year:         year,
		Resolution:   m.Resolution,
		Source:       m.Source,
		AudioInfo:    strings.Join(m.AudioCodecs, ","),
		VideoInfo:    strings.Join(m.VideoCodecs, ","),
		Version:      m.Version,
		Collection:   m.Collection,
		EpisodeStart: m.EpisodeStart,
		EpisodeEnd:   m.EpisodeEnd,
		Point5:       m.Point5,
	}
}
