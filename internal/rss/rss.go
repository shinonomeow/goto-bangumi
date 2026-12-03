// Package rss 负责拉取并解析 RSS 2.0 XML，产出结构化的订阅源与条目信息。
package rss

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Source 标识 RSS 订阅源所属站点。
type Source string

const (
	SourceUnknown Source = ""
	SourceMikan   Source = "mikan"
	SourceAniBT   Source = "anibt"
	SourceNyaa    Source = "nyaa"
)

// FeedType 表示 RSS 订阅源对应的页面类型。
type FeedType string

const (
	FeedTypeUnknown         FeedType = ""
	FeedTypeBangumiSubgroup FeedType = "bangumi_subgroup" // 单部番剧 + 指定字幕组
	FeedTypeBangumi         FeedType = "bangumi"          // 单部番剧（不限字幕组）
	FeedTypeSubgroup        FeedType = "subgroup"         // 指定字幕组（多部番剧）
	FeedTypeClassic         FeedType = "classic"          // 全站最新
	FeedTypeSearch          FeedType = "search"           // 关键词搜索
	FeedTypeSubscription    FeedType = "subscription"     // 个人订阅
)

// Scope 表示 RSS 订阅源的收敛层级（番剧是否收敛 × 字幕组是否收敛）。
type Scope string

const (
	ScopeUnknown         Scope = ""
	ScopeAggregate       Scope = "aggregate"        // 多番多组（合集）：Classic / Search / Subscription
	ScopeSubgroup        Scope = "subgroup"         // 多番单组（单个字幕组）
	ScopeBangumi         Scope = "bangumi"          // 单番多组（单部动漫、不限字幕组）
	ScopeBangumiSubgroup Scope = "bangumi_subgroup" // 单番单组（单部动漫 + 单个字幕组）
)

// Scope 返回当前页面类型对应的收敛层级。
func (t FeedType) Scope() Scope {
	switch t {
	case FeedTypeBangumiSubgroup:
		return ScopeBangumiSubgroup
	case FeedTypeBangumi:
		return ScopeBangumi
	case FeedTypeSubgroup:
		return ScopeSubgroup
	case FeedTypeClassic, FeedTypeSearch, FeedTypeSubscription:
		return ScopeAggregate
	default:
		return ScopeUnknown
	}
}

// Getter 定义拉取 RSS 原始内容所需的最小网络能力（*network.Client 天然实现）。
type Getter interface {
	Get(ctx context.Context, url string) ([]byte, error)
}

// Client 封装 RSS 拉取与解析，显式持有底层 Getter 依赖。
type Client struct {
	getter Getter
}

// NewClient 创建 RSS 客户端，getter 必须显式注入。
func NewClient(getter Getter) *Client {
	return &Client{getter: getter}
}

// Feed 表示解析后的 RSS 频道信息及条目列表。
type Feed struct {
	Source Source
	Type   FeedType
	Title  string
	Link   string
	Items  []Item
}

// Item 表示单条 RSS 条目的规范化信息。
type Item struct {
	// Title 经过换行、零宽字符、全角括号与首尾空白规范化后的条目标题。
	Title string
	// TorrentURL 种子或磁力链接（优先取 <enclosure url>，否则回退到 <link>）。
	TorrentURL string
	// Homepage 条目详情页地址（存在 <enclosure> 时取 <link>；否则若 <guid isPermaLink="true"> 则取其值）。
	Homepage string
}

// site 描述单个已知站点的识别与页面分类规则。
type site struct {
	source   Source
	match    func(attrs []xml.Attr, title string) bool
	feedType func(u *url.URL) FeedType
}

// sites 按顺序匹配已知站点；未命中则跳过页面检测，直接按通用 RSS 解析。
var sites = []site{
	mikanSite,
	anibtSite,
	nyaaSite,
}

func matchSite(attrs []xml.Attr, title string) *site {
	for i := range sites {
		if sites[i].match(attrs, title) {
			return &sites[i]
		}
	}
	return nil
}

// Parse 单遍流式解析 RSS 2.0 XML 并返回规范化后的 Feed。
// 流程：先读取根节点属性与频道头部，遇首个 <item>（或 </channel>）时匹配已知站点；
// 命中已知站点后再按 rawURL 识别页面类型，未命中则跳过页面检测直接按通用 RSS 解析。
// rawURL 为空时 Feed.Type 为 FeedTypeUnknown。
func Parse(data []byte, rawURL string) (*Feed, error) {
	return parseFeed(data, rawURL)
}

// Fetch 拉取并解析指定 URL 的 RSS 订阅源。
// 返回错误以区分网络请求失败、非 RSS 响应与合法的空 RSS（空 RSS 示例: https://mikanani.me/RSS/Search?searchstr=ANININI）。
func (c *Client) Fetch(ctx context.Context, rawURL string) (*Feed, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("fetch RSS: empty URL")
	}

	body, err := c.getter.Get(ctx, rawURL)
	if err != nil {
		return nil, err
	}

	feed, err := Parse(body, rawURL)
	if err != nil {
		return nil, fmt.Errorf("fetch RSS %s: %w", rawURL, err)
	}
	return feed, nil
}
