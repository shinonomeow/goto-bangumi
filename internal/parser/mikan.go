package parser

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
)

var (
	bangumiPosterMarker = []byte(`<div class="bangumi-poster`)
	posterURLPrefix     = []byte(`url('`)
	bangumiTitleMarker  = []byte(`<p class="bangumi-title"><a`)
	aCloseTag           = []byte("</a>")
	rssLinkPrefix       = []byte("/RSS/Bangumi?bangumiId=")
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
	client := network.Default()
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
	client := network.Default()
	content, err := client.Get(ctx, homepage)
	if err != nil {
		return "", err
	}

	return p.extractPosterLink(content, homepage)
}

// parseHTML 通过字节匹配解析 Mikan 网页的 HTML 内容，避免构建 DOM 树
func (p *MikanParser) parseHTML(content []byte, pageURL string) (*model.MikanItem, error) {
	info := model.NewMikanItem()

	// 先定位 bangumi-poster 跳过前面无关 HTML，后续标题和 RSS 链接紧随其后
	if idx := bytes.Index(content, bangumiPosterMarker); idx >= 0 {
		content = content[idx:]
	}

	// 1. 查找 RSS 链接并提取 Mikan ID
	rssLink := p.findRSSLink(content)
	// 没有这个 link , 说明还没有更新
	if len(rssLink) == 0 {
		return nil, &apperrors.ParseError{Err: fmt.Errorf("RSS link not found")}
	}
	id, err := p.extractMikanID(rssLink)
	if err != nil {
		return nil, &apperrors.ParseError{Err: fmt.Errorf("failed to extract Mikan ID: %w", err)}
	}
	info.ID = id

	// 2. 查找 <p class="bangumi-title"> 中的官方标题
	officialTitle := p.findBangumiTitle(content)
	if officialTitle == "" {
		return info, nil // 找不到标题，返回空信息
	}
	// 去除标题中的季度信息
	info.OfficialTitle, info.Season = stripMikanSeason(officialTitle)

	// 3. 提取封面图片链接
	info.PosterLink, err = p.extractPosterLink(content, pageURL)
	if err != nil {
		return info, err
	}

	return info, nil
}

// findBangumiTitle 查找 <p class="bangumi-title"><a ...>官方标题</a> 中的文本内容
func (p *MikanParser) findBangumiTitle(content []byte) string {
	_, rest, ok := bytes.Cut(content, bangumiTitleMarker)
	if !ok {
		return ""
	}
	_, rest, ok = bytes.Cut(rest, []byte(">"))
	if !ok {
		return ""
	}
	raw, _, ok := bytes.Cut(rest, aCloseTag)
	if !ok {
		return ""
	}
	return html.UnescapeString(strings.TrimSpace(string(raw)))
}

// findRSSLink 查找 /RSS/Bangumi?bangumiId=... 链接
func (p *MikanParser) findRSSLink(content []byte) []byte {
	idx := bytes.Index(content, rssLinkPrefix)
	if idx < 0 {
		return nil
	}
	link, _, _ := bytes.Cut(content[idx:], []byte(`"`))
	return link
}

// extractMikanID 从 RSS URL 中提取 Mikan ID
func (p *MikanParser) extractMikanID(rssURL []byte) (int, error) {
	// 示例: /RSS/Bangumi?bangumiId=3060&subgroupid=583
	raw, _, _ := bytes.Cut(bytes.TrimPrefix(rssURL, rssLinkPrefix), []byte("&"))
	if len(raw) == 0 {
		return 0, &apperrors.ParseError{Err: fmt.Errorf("bangumiId not found in URL")}
	}

	// 转换为整数返回
	id, err := strconv.Atoi(string(raw))
	if err != nil {
		return 0, &apperrors.ParseError{Err: fmt.Errorf("invalid bangumiId: %w", err)}
	}
	return id, nil
}

// extractPosterLink 提取封面图片链接
func (p *MikanParser) extractPosterLink(content []byte, pageURL string) (string, error) {
	// 查找 <div class="bangumi-poster..." style="background-image: url('...')">
	_, rest, ok := bytes.Cut(content, bangumiPosterMarker)
	if !ok {
		return "", &apperrors.ParseError{Err: fmt.Errorf("bangumi-poster div not found")}
	}
	_, rest, ok = bytes.Cut(rest, posterURLPrefix)
	if !ok {
		return "", &apperrors.ParseError{Err: fmt.Errorf("poster URL not found in style")}
	}
	raw, _, ok := bytes.Cut(rest, []byte("'"))
	if !ok || len(raw) == 0 {
		return "", &apperrors.ParseError{Err: fmt.Errorf("poster URL not found in style")}
	}
	raw, _, _ = bytes.Cut(raw, []byte("?"))
	posterLink := string(raw)

	// 解析根域名
	u, err := url.Parse(pageURL)
	if err != nil {
		return posterLink, &apperrors.ParseError{Err: fmt.Errorf("failed to parse page URL: %w", err)}
	}
	// 拼接完整 URL
	if strings.HasPrefix(posterLink, "/") {
		return "https://" + u.Host + posterLink, nil
	}
	return posterLink, nil
}
