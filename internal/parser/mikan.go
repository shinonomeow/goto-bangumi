package parser

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"goto-bangumi/internal/model"
)

// MikanInfo 表示从 Mikan 番剧页面解析出的结构化元数据。
type MikanInfo struct {
	ID            int
	OfficialTitle string
	Season        int
	PosterLink    string
}

// ToAnimeSource 将 Mikan 解析结果转换为统一的数据库外部源快照模型。
func (m *MikanInfo) ToAnimeSource(syncedAt time.Time) model.AnimeSource {
	return model.AnimeSource{
		Provider:   model.ProviderMikan,
		ExternalID: strconv.Itoa(m.ID),
		Season:     m.Season,
		Title:      m.OfficialTitle,
		PosterURL:  m.PosterLink,
		SyncedAt:   syncedAt,
	}
}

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
	if inner, ok := strings.CutPrefix(suffix, "第"); ok {
		if inner, ok := strings.CutSuffix(inner, "季"); ok {
			if r, size := utf8.DecodeRuneInString(inner); size > 0 && size == len(inner) {
				if val, ok := parseChineseSeasonRune(r); ok {
					return prefix, val
				}
				if r >= '1' && r <= '9' {
					return prefix, int(r - '0')
				}
				return prefix, 1
			}
		}
	}

	return title, 1
}

// ParseMikan 请求并解析 Mikan 番剧页面信息
func (p *Parser) ParseMikan(ctx context.Context, homepage string) (*MikanInfo, error) {
	// Fetch HTML content from the URL
	content, err := p.httpClient().Get(ctx, homepage)
	if err != nil {
		// network 层已按 HTTP 语义打好 Kind 标签（404 未收录为 ErrNotFound，网络问题为 ErrTransient），直接传递
		return nil, err
	}
	// parse mikan html content
	return parseMikanHTML(content, homepage)
}

// ParseMikanPoster 请求 Mikan 页面并提取封面图片链接
func (p *Parser) ParseMikanPoster(ctx context.Context, homepage string) (string, error) {
	// Fetch HTML content from the URL
	content, err := p.httpClient().Get(ctx, homepage)
	if err != nil {
		return "", err
	}

	return extractPosterLink(content, homepage)
}

// parseMikanHTML 通过字节匹配解析 Mikan 网页的 HTML 内容，避免构建 DOM 树
func parseMikanHTML(content []byte, pageURL string) (*MikanInfo, error) {
	info := &MikanInfo{Season: 1}

	// 先定位 bangumi-poster 跳过前面无关 HTML，后续标题和 RSS 链接紧随其后
	if idx := bytes.Index(content, bangumiPosterMarker); idx >= 0 {
		content = content[idx:]
	}

	// 1. 查找 RSS 链接并提取 Mikan ID
	rssLink := findRSSLink(content)
	// 没有这个 link , 说明还没有更新
	if len(rssLink) == 0 {
		return nil, errors.New("RSS link not found")
	}
	id, err := extractMikanID(rssLink)
	if err != nil {
		return nil, fmt.Errorf("failed to extract Mikan ID: %w", err)
	}
	info.ID = id

	// 2. 查找 <p class="bangumi-title"> 中的官方标题
	officialTitle := findBangumiTitle(content)
	if officialTitle == "" {
		return info, nil // 找不到标题，返回空信息
	}
	// 去除标题中的季度信息
	info.OfficialTitle, info.Season = stripMikanSeason(officialTitle)

	// 3. 提取封面图片链接
	info.PosterLink, err = extractPosterLink(content, pageURL)
	if err != nil {
		return nil, err
	}

	return info, nil
}

// findBangumiTitle 查找 <p class="bangumi-title"><a ...>官方标题</a> 中的文本内容
func findBangumiTitle(content []byte) string {
	_, rest, ok := bytes.Cut(content, bangumiTitleMarker)
	if !ok {
		return ""
	}
	idx := bytes.IndexByte(rest, '>')
	if idx < 0 {
		return ""
	}
	raw, _, ok := bytes.Cut(rest[idx+1:], aCloseTag)
	if !ok {
		return ""
	}
	return html.UnescapeString(strings.TrimSpace(string(raw)))
}

// findRSSLink 查找 /RSS/Bangumi?bangumiId=... 链接
func findRSSLink(content []byte) []byte {
	idx := bytes.Index(content, rssLinkPrefix)
	if idx < 0 {
		return nil
	}
	rest := content[idx:]
	if end := bytes.IndexByte(rest, '"'); end >= 0 {
		return rest[:end]
	}
	return rest
}

// extractMikanID 从 RSS URL 中提取 Mikan ID
func extractMikanID(rssURL []byte) (int, error) {
	// 示例: /RSS/Bangumi?bangumiId=3060&subgroupid=583
	raw := bytes.TrimPrefix(rssURL, rssLinkPrefix)
	if end := bytes.IndexByte(raw, '&'); end >= 0 {
		raw = raw[:end]
	}
	if len(raw) == 0 {
		return 0, errors.New("bangumiId not found in URL")
	}

	// 转换为整数返回
	id, err := strconv.Atoi(string(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid bangumiId: %w", err)
	}
	return id, nil
}

// extractPosterLink 提取封面图片链接
func extractPosterLink(content []byte, pageURL string) (string, error) {
	// 查找 <div class="bangumi-poster..." style="background-image: url('...')">
	_, rest, ok := bytes.Cut(content, bangumiPosterMarker)
	if !ok {
		return "", errors.New("bangumi-poster div not found")
	}
	_, rest, ok = bytes.Cut(rest, posterURLPrefix)
	if !ok {
		return "", errors.New("poster URL not found in style")
	}
	end := bytes.IndexByte(rest, '\'')
	if end <= 0 {
		return "", errors.New("poster URL not found in style")
	}
	raw := rest[:end]
	if q := bytes.IndexByte(raw, '?'); q >= 0 {
		raw = raw[:q]
	}
	posterLink := string(raw)

	// 解析根域名
	u, err := url.Parse(pageURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse page URL: %w", err)
	}
	// 拼接完整 URL
	if strings.HasPrefix(posterLink, "/") {
		return cmp.Or(u.Scheme, "https") + "://" + u.Host + posterLink, nil
	}
	return posterLink, nil
}
