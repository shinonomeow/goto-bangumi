package rss

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// parseFeed 单遍流式解析 RSS 2.0 XML：
// 显式约束根节点为 <rss> 并包含 <channel>，避免服务端返回 HTML 错误页或其他非 RSS XML 时被静默解析为空 Feed；
// 在读取完频道头部（首个 <item> 之前或 </channel> 处）执行站点与页面检测，再流式解码条目。
func parseFeed(data []byte, rawURL string) (*Feed, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))

	root, err := nextStartElement(dec)
	if err != nil {
		return nil, fmt.Errorf("parse RSS XML: %w", err)
	}
	if root.Name.Local != "rss" {
		return nil, fmt.Errorf("parse RSS XML: expected element type <rss> but have <%s>", root.Name.Local)
	}

	var feed *Feed
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("parse RSS XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space == "" && t.Name.Local == "channel" && feed == nil {
				feed, err = parseChannel(dec, root.Attr, rawURL)
				if err != nil {
					return nil, err
				}
			} else if err := dec.Skip(); err != nil {
				return nil, fmt.Errorf("parse RSS XML: %w", err)
			}
		case xml.EndElement:
			if feed == nil {
				return nil, errors.New("parse RSS XML: missing channel element")
			}
			return feed, nil
		}
	}
}

func nextStartElement(dec *xml.Decoder) (xml.StartElement, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se, nil
		}
	}
}

func parseChannel(dec *xml.Decoder, rootAttrs []xml.Attr, rawURL string) (*Feed, error) {
	feed := &Feed{
		Items: make([]Item, 0),
	}

	detected := false
	detect := func() {
		if detected {
			return
		}
		detected = true
		s := matchSite(rootAttrs, feed.Title)
		if s == nil {
			// 未命中已知站点时跳过页面检测，直接按通用 RSS 返回。
			return
		}
		feed.Source = s.source
		if s.feedType != nil {
			if trimmed := strings.TrimSpace(rawURL); trimmed != "" {
				if u, err := url.Parse(trimmed); err == nil {
					feed.Type = s.feedType(u)
				}
			}
		}
	}

	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("parse RSS XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != "" {
				// 忽略 <atom:link /> 等带命名空间的节点，避免覆盖标准 RSS <link>。
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("parse RSS XML: %w", err)
				}
				continue
			}
			switch t.Name.Local {
			case "title":
				var title string
				if err := dec.DecodeElement(&title, &t); err != nil {
					return nil, fmt.Errorf("parse RSS XML: %w", err)
				}
				feed.Title = strings.TrimSpace(title)
			case "link":
				var link string
				if err := dec.DecodeElement(&link, &t); err != nil {
					return nil, fmt.Errorf("parse RSS XML: %w", err)
				}
				if feed.Link == "" {
					feed.Link = strings.TrimSpace(link)
				}
			case "item":
				detect()
				item, ok, err := decodeItem(dec)
				if err != nil {
					return nil, fmt.Errorf("parse RSS XML: %w", err)
				}
				if ok {
					feed.Items = append(feed.Items, item)
				}
			default:
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("parse RSS XML: %w", err)
				}
			}
		case xml.EndElement:
			detect()
			return feed, nil
		}
	}
}

// decodeItem 流式读取单个 <item> 节点，仅提取标题、链接、enclosure 与 isPermaLink="true" 的 guid，其余子节点直接跳过。
func decodeItem(dec *xml.Decoder) (Item, bool, error) {
	var title, itemLink, enclosureURL, guidLink string

	for {
		tok, err := dec.Token()
		if err != nil {
			return Item{}, false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != "" {
				if err := dec.Skip(); err != nil {
					return Item{}, false, err
				}
				continue
			}
			switch t.Name.Local {
			case "title":
				if err := dec.DecodeElement(&title, &t); err != nil {
					return Item{}, false, err
				}
			case "link":
				if err := dec.DecodeElement(&itemLink, &t); err != nil {
					return Item{}, false, err
				}
			case "enclosure":
				enclosureURL = strings.TrimSpace(attrValue(t.Attr, "url"))
				if err := dec.Skip(); err != nil {
					return Item{}, false, err
				}
			case "guid":
				if strings.EqualFold(strings.TrimSpace(attrValue(t.Attr, "isPermaLink")), "true") {
					var val string
					if err := dec.DecodeElement(&val, &t); err != nil {
						return Item{}, false, err
					}
					guidLink = strings.TrimSpace(val)
				} else if err := dec.Skip(); err != nil {
					return Item{}, false, err
				}
			default:
				if err := dec.Skip(); err != nil {
					return Item{}, false, err
				}
			}
		case xml.EndElement:
			itemLink = strings.TrimSpace(itemLink)

			var torrentURL, homepage string
			if enclosureURL != "" {
				torrentURL = enclosureURL
				homepage = itemLink
			} else {
				torrentURL = itemLink
				homepage = guidLink
			}
			if torrentURL == "" {
				return Item{}, false, nil
			}
			return Item{
				Title:      normalizeTitle(title),
				TorrentURL: torrentURL,
				Homepage:   homepage,
			}, true, nil
		}
	}
}

func attrValue(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Space == "" && a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// hasXMLNS 检查 XML 节点属性中是否声明了指定前缀的 xmlns（供 AniBT、Nyaa 等站点复用）。
func hasXMLNS(attrs []xml.Attr, prefix string) bool {
	return slices.ContainsFunc(attrs, func(attr xml.Attr) bool {
		return attr.Name.Space == "xmlns" && attr.Name.Local == prefix
	})
}

// hasQuery 大小写不敏感地检查 URL 查询参数中是否存在任意非空目标键（供 Mikan、AniBT 等站点复用）。
func hasQuery(q url.Values, keys ...string) bool {
	for k, vals := range q {
		if !slices.ContainsFunc(keys, func(want string) bool { return strings.EqualFold(k, want) }) {
			continue
		}
		if slices.ContainsFunc(vals, func(v string) bool { return strings.TrimSpace(v) != "" }) {
			return true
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
