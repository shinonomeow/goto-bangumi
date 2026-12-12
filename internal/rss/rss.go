// Package rss 负责拉取并解析 RSS 2.0 XML，产出结构化的订阅源与条目信息。
package rss

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Source 标识 RSS 订阅源所属站点。
// 仅区分含站点额外信息的已知站点（Mikan、AniBT），其余站点归为 SourceUnknown 按通用 RSS 解析。
type Source string

const (
	SourceUnknown Source = ""
	SourceMikan   Source = "mikan"
	SourceAniBT   Source = "anibt"
)

// Scope 表示 RSS 订阅源的收敛层级（番剧是否收敛 × 字幕组是否收敛）。
// 仅单番单组（ScopeBangumiSubgroup）为非聚合类，其余收敛层级均属于聚合类。
type Scope string

const (
	ScopeUnknown         Scope = ""
	ScopeBangumiSubgroup Scope = "bangumi_subgroup" // 单番单组：非聚合类，订阅指定番剧
	ScopeBangumi         Scope = "bangumi"          // 单番多组：聚合类，通常非常见情况
	ScopeSubgroup        Scope = "subgroup"         // 多番单组：聚合类，订阅单个字幕组的全部番剧
	ScopeMulti           Scope = "multi"            // 多番多组：聚合类，个人订阅 / 全站 / 搜索等
)

// IsAggregate 报告该订阅源是否为聚合类。
// 仅明确为单番单组（ScopeBangumiSubgroup）时返回 false，其余（含 ScopeUnknown）默认返回 true。
func (s Scope) IsAggregate() bool {
	return s != ScopeBangumiSubgroup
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
	Scope  Scope
	Title  string
	Link   string
	Items  []Item
}

// Item 表示单条 RSS 条目的规范化信息。
// 常规解析仅填充 Title 与 TorrentURL；站点专属额外信息按来源分别挂在 Mikan / AniBT 上。
type Item struct {
	// Title 经过换行、零宽字符、全角括号与首尾空白规范化后的条目标题。
	Title string
	// TorrentURL 种子或磁力链接（优先取 <enclosure url>，否则取 <link>）。
	TorrentURL string

	// Mikan 仅在 Mikan 源且存在条目额外信息时非 nil。
	Mikan *MikanItem
	// AniBT 仅在 AniBT 源且包含 <anibt:*> 扩展标签时非 nil。
	AniBT *AniBTItem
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
