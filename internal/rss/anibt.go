package rss

import (
	"encoding/xml"
	"net/url"
	"strings"
)

var anibtSite = site{
	source:   SourceAniBT,
	match:    isAniBT,
	feedType: detectAniBTFeedType,
}

// isAniBT 判断是否为 AniBT 源：单集源在根节点声明 xmlns:anibt，订阅合集源标题为 "AniBT Subscriptions"（均抗反代且空源有效）。
func isAniBT(attrs []xml.Attr, title string) bool {
	return title == "AniBT Subscriptions" || hasXMLNS(attrs, "anibt")
}

// detectAniBTFeedType 识别 AniBT 页面类型：
//   - /rss/anime.xml?bgmId=X&groupSlug=Y -> 单番单组（FeedTypeBangumiSubgroup，兼容 bangumiId/subgroupid）
//   - /rss/anime.xml?bgmId=X             -> 单番多组（FeedTypeBangumi，兼容 bangumiId）
//   - /rss/anime.xml?groupSlug=Y         -> 多番单组（FeedTypeSubgroup，兼容 subgroupid）
//   - /rss/group/{slug}.xml              -> 多番单组（FeedTypeSubgroup）
//   - /rss/magnets.xml                   -> 含 q 为关键词搜索（FeedTypeSearch）；否则为全站最新（FeedTypeClassic）
//   - /rss/subscriptions.xml             -> 个人订阅（FeedTypeSubscription）
func detectAniBTFeedType(u *url.URL) FeedType {
	path := strings.TrimSuffix(strings.ToLower(u.Path), "/")
	q := u.Query()

	switch path {
	case "/rss/anime.xml":
		hasBangumi := hasQuery(q, "bgmId", "bangumiId")
		hasSubgroup := hasQuery(q, "groupSlug", "subgroupid")
		switch {
		case hasBangumi && hasSubgroup:
			return FeedTypeBangumiSubgroup
		case hasBangumi:
			return FeedTypeBangumi
		case hasSubgroup:
			return FeedTypeSubgroup
		default:
			return FeedTypeUnknown
		}
	case "/rss/magnets.xml":
		if hasQuery(q, "q") {
			return FeedTypeSearch
		}
		return FeedTypeClassic
	case "/rss/subscriptions.xml":
		return FeedTypeSubscription
	}

	if rest, ok := strings.CutPrefix(path, "/rss/group/"); ok {
		if slug, ok := strings.CutSuffix(rest, ".xml"); ok && slug != "" && !strings.Contains(slug, "/") {
			return FeedTypeSubgroup
		}
	}
	return FeedTypeUnknown
}
