package rss

import (
	"encoding/xml"
	"net/url"
	"strings"
)

var mikanSite = site{
	source:   SourceMikan,
	match:    isMikan,
	feedType: detectMikanFeedType,
}

// isMikan 判断是否为 Mikan 源：官方与反代频道标题均以 "Mikan Project" 开头（空源也有效）。
func isMikan(_ []xml.Attr, title string) bool {
	return strings.HasPrefix(title, "Mikan Project")
}

// detectMikanFeedType 识别 Mikan 页面类型：
//   - /RSS/Bangumi?bangumiId=X&subgroupid=Y -> 单番单组（FeedTypeBangumiSubgroup）
//   - /RSS/Bangumi?bangumiId=X              -> 单番多组（FeedTypeBangumi）
//   - /RSS/Classic                          -> 全站最新（FeedTypeClassic）
//   - /RSS/Search                           -> 关键词搜索（FeedTypeSearch）
//   - /RSS/MyBangumi                        -> 个人订阅（FeedTypeSubscription）
func detectMikanFeedType(u *url.URL) FeedType {
	q := u.Query()
	switch strings.TrimSuffix(strings.ToLower(u.Path), "/") {
	case "/rss/bangumi":
		if !hasQuery(q, "bangumiId") {
			return FeedTypeUnknown
		}
		if hasQuery(q, "subgroupid") {
			return FeedTypeBangumiSubgroup
		}
		return FeedTypeBangumi
	case "/rss/classic":
		return FeedTypeClassic
	case "/rss/search":
		return FeedTypeSearch
	case "/rss/mybangumi":
		return FeedTypeSubscription
	default:
		return FeedTypeUnknown
	}
}
