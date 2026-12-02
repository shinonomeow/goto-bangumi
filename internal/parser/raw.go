package parser

import (
	"strings"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/model"
)

var ParserConfig *conf.RssParserConfig

func init() {
	ParserConfig = &conf.RssParserConfig{}
}

func Init(config *conf.RssParserConfig) {
	if config != nil {
		ParserConfig = config
		InitTmdb(config.TmdbAPIKey)
	}
	InitTitleRules()
}

type RawParse struct{}

func (p *RawParse) Parse(title string) *model.Bangumi {
	episode := ParseTitle(title)
	// 合集或未解析出单集集数时返回 nil
	if !episode.HasEpisode() {
		return nil
	}
	return &model.Bangumi{
		OfficialTitle: episode.Title,
		Year:          episode.Year,
		Season:        episode.Season,
		EpsCollect:    false,
		Offset:        0,
		IncludeFilter: strings.Join(ParserConfig.Include, ","),
		ExcludeFilter: strings.Join(ParserConfig.Filter, ","),
		Parse:         "raw",
		RSSLink:       "",
		PosterLink:    "",
	}
}
