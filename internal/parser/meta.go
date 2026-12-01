// Package parser 封装动漫标题基础解析（基于 github.com/shinonomeow/AniTitleParser），
// 并额外提供 TMDB、Mikan 及本地路径解析功能，TODO: bangumi 解析未做
package parser

import (
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"goto-bangumi/internal/model"

	anititleparser "github.com/shinonomeow/AniTitleParser"
)

// defaultPatchDir 用户自定义标题解析补丁目录（写死，不通过配置文件控制）
const defaultPatchDir = "./config/patches"

var titleRules atomic.Pointer[anititleparser.Rules]

func init() {
	titleRules.Store(anititleparser.DefaultRules())
}

// loadTitleRules 从指定目录加载叠加补丁规则；目录不存在或加载失败时回退默认规则
func loadTitleRules(dir string) *anititleparser.Rules {
	rules, err := anititleparser.LoadRulesDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			slog.Debug("[parser] 未找到自定义补丁目录，使用内置默认规则", "dir", dir)
		} else {
			slog.Warn("[parser] 加载自定义补丁规则失败，回退内置默认规则", "dir", dir, "error", err)
		}
		return anititleparser.DefaultRules()
	}
	slog.Info("[parser] 已加载自定义补丁规则", "dir", dir)
	return rules
}

// InitTitleRules 从固定补丁目录加载标题解析规则
func InitTitleRules() {
	titleRules.Store(loadTitleRules(defaultPatchDir))
}

// ParseTitle 使用 AniTitleParser 解析视频/种子标题，并转换为项目内部 EpisodeMetadata
func ParseTitle(title string) *model.EpisodeMetadata {
	rules := titleRules.Load()
	if rules == nil {
		rules = anititleparser.DefaultRules()
	}
	return toEpisodeMetadata(anititleparser.NewWithRules(rules).Parse(title))
}

// toEpisodeMetadata 将上游 anititleparser.Metadata 映射为持久化模型 model.EpisodeMetadata
func toEpisodeMetadata(m *anititleparser.Metadata) *model.EpisodeMetadata {
	if m == nil {
		return &model.EpisodeMetadata{
			Season:  1,
			Version: 1,
		}
	}

	year := ""
	if m.Year > 0 {
		year = strconv.Itoa(m.Year)
	}

	return &model.EpisodeMetadata{
		Title:        m.Title,
		Season:       m.Season,
		SeasonRaw:    m.SeasonRaw,
		Episode:      m.Episode,
		EpisodeRaw:   m.EpisodeRaw,
		Sub:          m.Sub(),
		SubType:      m.SubType,
		Group:        m.Group(),
		Year:         year,
		Resolution:   m.Resolution,
		Source:       m.Source,
		AudioInfo:    strings.Join(m.AudioCodecs, ","),
		VideoInfo:    strings.Join(m.VideoCodecs, ","),
		Version:      m.Version,
		Collection:   m.Collection,
		EpisodeStart: m.EpisodeStart,
		EpisodeEnd:   m.EpisodeEnd,
		Point5:       m.Point5,
	}
}
