package rss

import (
	"net/url"
	"strings"
)

// MikanItem 表示 Mikan 站点的条目额外信息。
type MikanItem struct {
	// Homepage 条目详情页地址（如 /Home/Episode/<hash>），供后续解析官方番剧信息与海报。
	Homepage string
}

// isMikan 判断是否为 Mikan 源：官方与反代频道标题均以 "Mikan Project" 开头（空源也有效）。
func isMikan(title string) bool {
	return strings.HasPrefix(title, "Mikan Project")
}

// detectMikanScope 识别 Mikan 订阅源的收敛层级：
//   - /RSS/Bangumi?bangumiId=X&subgroupid=Y        -> 单番单组（ScopeBangumiSubgroup，非聚合）
//   - /RSS/Bangumi?bangumiId=X                     -> 单番多组（ScopeBangumi，聚合）
//   - /RSS/Classic / /RSS/Search / /RSS/MyBangumi  -> 多番多组（ScopeMulti，聚合）
func detectMikanScope(u *url.URL) Scope {
	q := u.Query()
	switch strings.TrimSuffix(strings.ToLower(u.Path), "/") {
	case "/rss/bangumi":
		if !hasQuery(q, "bangumiId") {
			return ScopeUnknown
		}
		if hasQuery(q, "subgroupid") {
			return ScopeBangumiSubgroup
		}
		return ScopeBangumi
	case "/rss/classic", "/rss/search", "/rss/mybangumi":
		return ScopeMulti
	default:
		return ScopeUnknown
	}
}

// fillMikanItem 提取 Mikan 条目的详情页链接（<link>）。
func fillMikanItem(item *Item, raw xmlItem) {
	homepage := plainLink(raw.Links)
	if homepage == "" {
		return
	}
	item.Mikan = &MikanItem{
		Homepage: homepage,
	}
}
