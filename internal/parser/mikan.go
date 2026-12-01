package parser

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/utils"

	"golang.org/x/net/html"
)

// parseChineseSeasonRune 将中文数字字符（含大写）转换为季度编号
func parseChineseSeasonRune(r rune) (int, bool) {
	switch r {
	case '一', '壹':
		return 1, true
	case '二', '贰':
		return 2, true
	case '三', '叁':
		return 3, true
	case '四', '肆':
		return 4, true
	case '五', '伍':
		return 5, true
	case '六', '陆':
		return 6, true
	case '七', '柒':
		return 7, true
	case '八', '捌':
		return 8, true
	case '九', '玖':
		return 9, true
	case '十':
		return 10, true
	default:
		return 0, false
	}
}

// stripMikanSeason 剥离 Mikan 官方标题末尾的季度后缀（如 " 第二季"、" 贰"），不使用正则
func stripMikanSeason(title string) (string, int) {
	idx := strings.LastIndexFunc(title, unicode.IsSpace)
	if idx < 0 {
		return title, 1
	}
	_, spaceSize := utf8.DecodeRuneInString(title[idx:])
	suffix := title[idx+spaceSize:]
	prefix := strings.TrimRightFunc(title[:idx], unicode.IsSpace)

	// 匹配末尾 " 贰"
	if suffix == "贰" {
		return prefix, 2
	}

	// 匹配末尾 " 第X季"
	if strings.HasPrefix(suffix, "第") && strings.HasSuffix(suffix, "季") {
		inner := strings.TrimSuffix(strings.TrimPrefix(suffix, "第"), "季")
		if utf8.RuneCountInString(inner) == 1 {
			r, _ := utf8.DecodeRuneInString(inner)
			if val, ok := parseChineseSeasonRune(r); ok {
				return prefix, val
			}
			if r >= '1' && r <= '9' {
				return prefix, int(r - '0')
			}
			return prefix, 1
		}
	}

	return title, 1
}

type MikanParser struct{}

func NewMikanParser() *MikanParser {
	return &MikanParser{}
}

func (p *MikanParser) Parse(ctx context.Context, homepage string) (*model.MikanItem, error) {
	// Fetch HTML content from the URL
	client := network.GetRequestClient()
	content, err := client.Get(ctx, homepage)
	if err != nil {
		// network 层已经返回 NetworkError，直接传递
		return nil, err
	}
	// parse mikan html content
	return p.parseHTML(content, homepage)
}

func (p *MikanParser) PosterParse(ctx context.Context, homepage string) (string, error) {
	// Fetch HTML content from the URL
	client := network.GetRequestClient()
	content, err := client.Get(ctx, homepage)
	if err != nil {
		return "", err
	}

	doc, err := html.Parse(bytes.NewReader(content))
	if err != nil {
		return "", &apperrors.ParseError{Err: fmt.Errorf("failed to parse HTML: %w", err)}
	}
	return p.extractPosterLink(doc, homepage)
}

// parseHTML 解析 Mikan 网页的 HTML 内容
func (p *MikanParser) parseHTML(content []byte, pageURL string) (*model.MikanItem, error) {
	doc, err := html.Parse(bytes.NewReader(content))
	if err != nil {
		return nil, &apperrors.ParseError{Err: fmt.Errorf("failed to parse HTML: %w", err)}
	}
	info := model.NewMikanItem()

	// 1. 查找 RSS 链接并提取 Mikan ID
	rssLink := p.findRSSLink(doc)
	// 没有这个 link , 说明还没有更新
	if rssLink == "" {
		return nil, &apperrors.ParseError{Err: fmt.Errorf("RSS link not found")}
	}
	id, err := p.extractMikanID(rssLink)
	if err != nil {
		return nil, &apperrors.ParseError{Err: fmt.Errorf("failed to extract Mikan ID: %w", err)}
	}
	info.ID = id

	// 2. 查找 <p class="bangumi-title"> 中的官方标题
	officialTitle := p.findBangumiTitle(doc)
	if officialTitle == "" {
		return info, nil // 找不到标题，返回空信息
	}
	// 去除标题中的季度信息
	info.OfficialTitle, info.Season = stripMikanSeason(strings.TrimSpace(officialTitle))

	// 3. 提取封面图片链接
	info.PosterLink, err = p.extractPosterLink(doc, pageURL)
	if err != nil {
		return info, err
	}

	return info, nil
}

// TODO: 可以直接用字符匹配来优化速度, 但优先度不高, 速度现在能接受
// findBangumiTitle 查找 <p class="bangumi-title"> 中的文本内容
func (p *MikanParser) findBangumiTitle(n *html.Node) string {
	if n.Type == html.ElementNode && n.Data == "p" {
		if utils.HasClass(n, "bangumi-title") {
			return utils.GetTextContent(n)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if result := p.findBangumiTitle(c); result != "" {
			return result
		}
	}
	return ""
}

// findRSSLink 查找 <a href="/RSS/Bangumi?bangumiId=..."> 链接
func (p *MikanParser) findRSSLink(n *html.Node) string {
	if n.Type == html.ElementNode && n.Data == "a" {
		href := utils.GetAttr(n, "href")
		if strings.HasPrefix(href, "/RSS/Bangumi?bangumiId=") {
			return href
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if result := p.findRSSLink(c); result != "" {
			return result
		}
	}
	return ""
}

// extractMikanID 从 RSS URL 中提取 Mikan ID（使用 net/url，不用正则）
func (p *MikanParser) extractMikanID(rssURL string) (int, error) {
	// 示例: /RSS/Bangumi?bangumiId=3060&subgroupid=583
	u, err := url.Parse(rssURL)
	if err != nil {
		return 0, &apperrors.ParseError{Err: fmt.Errorf("failed to parse RSS URL: %w", err)}
	}

	bangumiID := u.Query().Get("bangumiId")
	// subgroupID := u.Query().Get("subgroupid")

	if bangumiID == "" {
		return 0, &apperrors.ParseError{Err: fmt.Errorf("bangumiId not found in URL")}
	}

	// 转换为整数返回
	id, err := strconv.Atoi(bangumiID)
	if err != nil {
		return 0, &apperrors.ParseError{Err: fmt.Errorf("invalid bangumiId: %w", err)}
	}
	return id, nil
}

// extractPosterLink 提取封面图片链接
func (p *MikanParser) extractPosterLink(n *html.Node, pageURL string) (string, error) {
	// 查找 <div class="bangumi-poster" style="background-image: url('...')">
	posterDiv := p.findBangumiPoster(n)
	if posterDiv == "" {
		return "", &apperrors.ParseError{Err: fmt.Errorf("bangumi-poster div not found")}
	}

	// 从 style 属性中提取 URL
	// 示例: "background-image: url('/images/Bangumi/...')"
	posterLink := utils.ExtractURLFromStyle(posterDiv)
	if posterLink == "" {
		return "", &apperrors.ParseError{Err: fmt.Errorf("poster URL not found in style")}
	} // 解析根域名
	u, err := url.Parse(pageURL)
	if err != nil {
		return posterLink, &apperrors.ParseError{Err: fmt.Errorf("failed to parse page URL: %w", err)}
	}
	// 拼接完整 URL
	posterLink = strings.Split(posterLink, "?")[0]
	if strings.HasPrefix(posterLink, "/") {
		return fmt.Sprintf("https://%s%s", u.Host, posterLink), nil
	}
	return posterLink, nil
}

// findBangumiPoster 查找 <div class="bangumi-poster"> 的 style 属性
func (p *MikanParser) findBangumiPoster(n *html.Node) string {
	if n.Type == html.ElementNode && n.Data == "div" {
		if utils.HasClass(n, "bangumi-poster") {
			return utils.GetAttr(n, "style")
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if result := p.findBangumiPoster(c); result != "" {
			return result
		}
	}
	return ""
}
