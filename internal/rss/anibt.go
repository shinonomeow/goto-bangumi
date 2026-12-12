package rss

import (
	"net/url"
	"strconv"
	"strings"
)

// AniBTItem 表示 AniBT 站点的条目额外信息（对应 XML 中的 <anibt:*> 扩展标签）。
// AniBT 个人订阅源（subscriptions.xml）不含 <anibt:*> 标签，此时 Item.AniBT 为 nil。
type AniBTItem struct {
	Type              string   // 内容类型，如 "anime"
	ReleaseID         string   // 发布 ID，如 "rel_dQn9LU-p212q"
	ReleasePageURL    string   // 发布详情页地址
	BgmID             string   // Bangumi.tv 番剧 Subject ID，如 "622288"
	AnimeTitle        string   // 番剧中文名
	AnimeTitleEnglish string   // 番剧英文名
	Episode           string   // 集数
	EpisodeKey        string   // 集数标识（如 "9"、"1-12"、"MOVIE"）
	Version           string   // 版本（如 "v1"、"v2"）
	GroupName         string   // 字幕组名称
	GroupSlug         string   // 字幕组标识
	Resolution        string   // 分辨率，如 "1080p"
	Languages         []string // 字幕语言列表，如 ["CHS", "JP"]
	Subtitle          string   // 字幕类型，如 "EMBEDDED"、"INTERNAL"、"NONE"
	Format            string   // 容器格式，如 "MP4"、"MKV"
	FileSize          int64    // 文件大小（字节）
	CustomTags        []string // 自定义标签，如 ["AVC", "8bit", "AAC"]
}

// xmlAniBTItem 映射 AniBT 条目中的 <anibt:*> 扩展字段，嵌入到 xmlItem 中随主 XML 一次解出。
type xmlAniBTItem struct {
	AniBTType              string   `xml:"type"`
	AniBTReleaseID         string   `xml:"releaseId"`
	AniBTReleasePageURL    string   `xml:"releasePageUrl"`
	AniBTBgmID             string   `xml:"bgmId"`
	AniBTAnimeTitle        string   `xml:"animeTitle"`
	AniBTAnimeTitleEnglish string   `xml:"animeTitleEnglish"`
	AniBTEpisode           string   `xml:"episode"`
	AniBTEpisodeKey        string   `xml:"episodeKey"`
	AniBTVersion           string   `xml:"version"`
	AniBTGroupName         string   `xml:"groupName"`
	AniBTGroupSlug         string   `xml:"groupSlug"`
	AniBTResolution        string   `xml:"resolution"`
	AniBTLanguages         []string `xml:"language"`
	AniBTSubtitle          string   `xml:"subtitle"`
	AniBTFormat            string   `xml:"format"`
	AniBTFileSize          string   `xml:"fileSize"`
	AniBTCustomTags        []string `xml:"customTag"`
}

// isAniBT 判断是否为 AniBT 源：频道标题含 "AniBT"（字幕组 / 全站 / 个人订阅），或频道描述以 "AniBT" 开头（单番源）。
func isAniBT(title, description string) bool {
	return strings.Contains(title, "AniBT") || strings.HasPrefix(description, "AniBT")
}

// detectAniBTScope 识别 AniBT 订阅源的收敛层级：
//   - /rss/anime.xml?bgmId=X&groupSlug=Y        -> 单番单组（ScopeBangumiSubgroup，非聚合；兼容 bangumiId/subgroupid）
//   - /rss/anime.xml?bgmId=X                    -> 单番多组（ScopeBangumi，聚合；兼容 bangumiId）
//   - /rss/anime.xml?groupSlug=Y                -> 多番单组（ScopeSubgroup，聚合；兼容 subgroupid）
//   - /rss/group/{slug}.xml                     -> 多番单组（ScopeSubgroup，聚合）
//   - /rss/magnets.xml / /rss/subscriptions.xml -> 多番多组（ScopeMulti，聚合）
func detectAniBTScope(u *url.URL) Scope {
	path := strings.TrimSuffix(strings.ToLower(u.Path), "/")
	q := u.Query()

	switch {
	case path == "/rss/anime.xml":
		hasBangumi := hasQuery(q, "bgmId", "bangumiId")
		hasSubgroup := hasQuery(q, "groupSlug", "subgroupid")
		switch {
		case hasBangumi && hasSubgroup:
			return ScopeBangumiSubgroup
		case hasBangumi:
			return ScopeBangumi
		case hasSubgroup:
			return ScopeSubgroup
		default:
			return ScopeUnknown
		}
	case strings.HasPrefix(path, "/rss/group/") && strings.HasSuffix(path, ".xml"):
		return ScopeSubgroup
	case path == "/rss/magnets.xml", path == "/rss/subscriptions.xml":
		return ScopeMulti
	default:
		return ScopeUnknown
	}
}

// fillAniBTItem 提取 AniBT 条目中的 <anibt:*> 结构化元数据；无扩展标签时保持 Item.AniBT 为 nil。
func fillAniBTItem(item *Item, raw xmlItem) {
	info := AniBTItem{
		Type:              strings.TrimSpace(raw.AniBTType),
		ReleaseID:         strings.TrimSpace(raw.AniBTReleaseID),
		ReleasePageURL:    strings.TrimSpace(raw.AniBTReleasePageURL),
		BgmID:             strings.TrimSpace(raw.AniBTBgmID),
		AnimeTitle:        strings.TrimSpace(raw.AniBTAnimeTitle),
		AnimeTitleEnglish: strings.TrimSpace(raw.AniBTAnimeTitleEnglish),
		Episode:           strings.TrimSpace(raw.AniBTEpisode),
		EpisodeKey:        strings.TrimSpace(raw.AniBTEpisodeKey),
		Version:           strings.TrimSpace(raw.AniBTVersion),
		GroupName:         strings.TrimSpace(raw.AniBTGroupName),
		GroupSlug:         strings.TrimSpace(raw.AniBTGroupSlug),
		Resolution:        strings.TrimSpace(raw.AniBTResolution),
		Languages:         trimNonEmpty(raw.AniBTLanguages),
		Subtitle:          strings.TrimSpace(raw.AniBTSubtitle),
		Format:            strings.TrimSpace(raw.AniBTFormat),
		CustomTags:        trimNonEmpty(raw.AniBTCustomTags),
	}
	if size, err := strconv.ParseInt(strings.TrimSpace(raw.AniBTFileSize), 10, 64); err == nil && size > 0 {
		info.FileSize = size
	}
	if info.isEmpty() {
		return
	}
	item.AniBT = &info
}

func (a AniBTItem) isEmpty() bool {
	return a.Type == "" &&
		a.ReleaseID == "" &&
		a.ReleasePageURL == "" &&
		a.BgmID == "" &&
		a.AnimeTitle == "" &&
		a.AnimeTitleEnglish == "" &&
		a.Episode == "" &&
		a.EpisodeKey == "" &&
		a.Version == "" &&
		a.GroupName == "" &&
		a.GroupSlug == "" &&
		a.Resolution == "" &&
		len(a.Languages) == 0 &&
		a.Subtitle == "" &&
		a.Format == "" &&
		a.FileSize == 0 &&
		len(a.CustomTags) == 0
}

func trimNonEmpty(values []string) []string {
	var out []string
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}
