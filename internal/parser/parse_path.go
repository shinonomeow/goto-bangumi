package parser

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// PathInfo 路径解析结果
type PathInfo struct {
	BangumiName  string // 番剧名称
	Year         string // 年份（可能为空）
	SeasonNumber int    // 季度编号
}

// ParsePath 从路径中解析 bangumi name, season number 和 year
// 输入格式示例:
//   - "进击的巨人 (2013)/Season 1"
//   - "进击的巨人/Season 2"
//   - "Frieren (2023)/Season 01"
func ParsePath(relativePath string) (PathInfo, error) {
	// 从中拿到 bangumi name, season, year
	bangumiPart, seasonPart, ok := strings.Cut(relativePath, string(filepath.Separator))
	if !ok || strings.ContainsRune(seasonPart, filepath.Separator) {
		return PathInfo{}, fmt.Errorf("invalid relative path format: %q", relativePath)
	}

	// 1. 从 bangumiPart 提取 bangumi name 和 year（可选）
	name, year := parseBangumiPart(bangumiPart)

	// 2. 从 seasonPart 提取 season number
	season, err := parseSeasonPart(seasonPart)
	if err != nil {
		return PathInfo{}, fmt.Errorf("parse season part %q: %w", seasonPart, err)
	}

	return PathInfo{
		BangumiName:  name,
		Year:         year,
		SeasonNumber: season,
	}, nil
}

// parseBangumiPart 从 bangumiPart 中提取 bangumi name 和 year
// 例如: "进击的巨人 (2013)" -> name: "进击的巨人", year: "2013"
//
//	"进击的巨人" -> name: "进击的巨人", year: ""
func parseBangumiPart(bangumiPart string) (string, string) {
	trimmed := strings.TrimSpace(bangumiPart)

	// 检查是否有括号包裹的年份
	before, ok := strings.CutSuffix(trimmed, ")")
	if !ok {
		return trimmed, ""
	}

	// 找到最后一个 "(" 的位置
	idx := strings.LastIndexByte(before, '(')
	if idx < 0 {
		return trimmed, ""
	}

	// 提取括号内的内容并检查是否是 4 位数字
	possibleYear := strings.TrimSpace(before[idx+1:])
	if isFourDigits(possibleYear) {
		return strings.TrimSpace(before[:idx]), possibleYear
	}

	return trimmed, ""
}

// isFourDigits 判断字符串是否为 4 位 ASCII 数字
func isFourDigits(s string) bool {
	if len(s) != 4 {
		return false
	}
	for i := range 4 {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseSeasonPart 从 seasonPart 中提取 season number
// 例如: "Season 1" -> 1
//
//	"Season 01" -> 1
//	"season 2" -> 2
func parseSeasonPart(seasonPart string) (int, error) {
	// 校验并移除 "season" 前缀（不区分大小写）
	fields := strings.Fields(seasonPart)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "season") {
		return 0, fmt.Errorf("invalid season format: %q", seasonPart)
	}

	// 尝试转换为数字
	num, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("invalid season number in %q: %w", seasonPart, err)
	}
	return num, nil
}
