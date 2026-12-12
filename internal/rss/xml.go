package rss

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// rssDocument 对应 RSS 2.0 根节点 <rss>。
type rssDocument struct {
	XMLName xml.Name    `xml:"rss"`
	Channel *xmlChannel `xml:"channel"`
}

// xmlChannel 对应 <channel> 节点。
// Links 用切片接收所有同名 <link>，避免 <atom:link /> 等带命名空间的空节点覆盖标准 RSS <link>。
type xmlChannel struct {
	Title       string    `xml:"title"`
	Description string    `xml:"description"`
	Links       []xmlLink `xml:"link"`
	Items       []xmlItem `xml:"item"`
}

type xmlLink struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

type xmlItem struct {
	Title     string       `xml:"title"`
	Links     []xmlLink    `xml:"link"`
	Enclosure xmlEnclosure `xml:"enclosure"`

	// 站点扩展字段（定义在各自站点文件中，非对应站点时忽略）
	xmlAniBTItem
}

type xmlEnclosure struct {
	URL string `xml:"url,attr"`
}

// Parse 解析 RSS 2.0 XML 并返回规范化后的 Feed。
// 显式约束根节点为 <rss> 并包含 <channel>，避免服务端返回 HTML 错误页或其他非 RSS XML 时被静默解析为空 Feed；
// 先根据频道标题与描述识别已知站点（Mikan、AniBT）与收敛层级，再对每条条目先做常规解析，并按站点补充专属额外信息。
func Parse(data []byte, rawURL string) (*Feed, error) {
	var doc rssDocument
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse RSS XML: %w", err)
	}
	if doc.Channel == nil {
		return nil, errors.New("parse RSS XML: missing channel element")
	}

	ch := doc.Channel
	title := strings.TrimSpace(ch.Title)
	description := strings.TrimSpace(ch.Description)
	source := detectSource(title, description)
	scope := detectScope(source, rawURL)

	items := make([]Item, 0, len(ch.Items))
	for _, raw := range ch.Items {
		// 1. 常规解析：提取所有站点通用的标题与种子链接
		item, ok := parseCommonItem(raw)
		if !ok {
			continue
		}
		// 2. 站点专属解析：补充 Mikan / AniBT 的额外信息
		switch source {
		case SourceMikan:
			fillMikanItem(&item, raw)
		case SourceAniBT:
			fillAniBTItem(&item, raw)
		}
		items = append(items, item)
	}

	return &Feed{
		Source: source,
		Scope:  scope,
		Title:  title,
		Link:   plainLink(ch.Links),
		Items:  items,
	}, nil
}

// plainLink 返回首个无命名空间的标准 RSS <link> 文本。
func plainLink(links []xmlLink) string {
	for _, l := range links {
		if l.XMLName.Space == "" {
			return strings.TrimSpace(l.Value)
		}
	}
	return ""
}

// parseCommonItem 执行通用 RSS 条目解析，仅提取规范化标题与种子链接；缺少有效链接时返回 false。
func parseCommonItem(raw xmlItem) (Item, bool) {
	torrentURL := strings.TrimSpace(raw.Enclosure.URL)
	if torrentURL == "" {
		torrentURL = plainLink(raw.Links)
	}
	if torrentURL == "" {
		return Item{}, false
	}

	return Item{
		Title:      normalizeTitle(raw.Title),
		TorrentURL: torrentURL,
	}, true
}

// detectSource 根据频道标题与描述识别已知站点（Mikan、AniBT），其余归为 SourceUnknown。
func detectSource(title, description string) Source {
	switch {
	case isMikan(title):
		return SourceMikan
	case isAniBT(title, description):
		return SourceAniBT
	default:
		return SourceUnknown
	}
}

// detectScope 根据已知站点和订阅链接识别 RSS 的收敛层级。
func detectScope(source Source, rawURL string) Scope {
	rawURL = strings.TrimSpace(rawURL)
	if source == SourceUnknown || rawURL == "" {
		return ScopeUnknown
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ScopeUnknown
	}
	switch source {
	case SourceMikan:
		return detectMikanScope(u)
	case SourceAniBT:
		return detectAniBTScope(u)
	default:
		return ScopeUnknown
	}
}

// hasQuery 大小写不敏感地检查 URL 查询参数中是否存在任意非空目标键（供 Mikan、AniBT 站点复用）。
func hasQuery(q url.Values, keys ...string) bool {
	for k, vals := range q {
		for _, want := range keys {
			if !strings.EqualFold(k, want) {
				continue
			}
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return true
				}
			}
		}
	}
	return false
}

// titleCleaner 清理 RSS 条目标题中的换行符与常见零宽字符（U+200B 零宽空格、U+FEFF BOM）。
var titleCleaner = strings.NewReplacer(
	"\r", "",
	"\n", "",
	"\u200b", "",
	"\ufeff", "",
)

// normalizeTitle 清理 RSS 条目标题中的换行、零宽字符与首尾空白，并将开头全角【】规范化为半角 []。
func normalizeTitle(title string) string {
	// title 里面可能有 "\r"、"\n" 或零宽空格（如 mikan_classic 中的 \u200b[DPGRAW]...）
	title = strings.TrimSpace(titleCleaner.Replace(title))
	// 如果以【开头，统一转换为半角方括号以便后续标题解析与匹配
	if strings.HasPrefix(title, "【") {
		title = strings.ReplaceAll(title, "【", "[")
		title = strings.ReplaceAll(title, "】", "]")
	}
	return title
}
