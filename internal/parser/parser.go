package parser

import (
	"context"
	"strings"
	"sync/atomic"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/network"
)

// HTTPClient 声明 parser 依赖的最小 HTTP 客户端能力（*network.Client 天然实现）。
type HTTPClient interface {
	Get(ctx context.Context, url string) ([]byte, error)
	GetJSON(ctx context.Context, url string, v any) error
}

// Parser 封装 Mikan / TMDB 网络解析与种子到番剧的多源聚合，显式持有客户端与配置依赖。
type Parser struct {
	client  HTTPClient
	tmdbKey string
	include string
	exclude string
}

// New 创建 Parser 实例。client 为 nil 时延迟回退到 network.Default()；cfg 为 nil 时使用默认配置。
func New(client HTTPClient, cfg *conf.RssParserConfig) *Parser {
	p := &Parser{
		client:  client,
		tmdbKey: fallbackK(),
	}
	if cfg != nil {
		if cfg.TmdbAPIKey != "" {
			p.tmdbKey = cfg.TmdbAPIKey
		}
		p.include = strings.Join(cfg.Include, ",")
		p.exclude = strings.Join(cfg.Filter, ",")
	}
	return p
}

// httpClient 返回当前 Parser 使用的 HTTP 客户端，未显式注入时回退到 network.Default()。
func (p *Parser) httpClient() HTTPClient {
	if p != nil && p.client != nil {
		return p.client
	}
	return network.Default()
}

// DefaultFilters 返回当前 Parser 配置的默认包含与排除正则规则。
func (p *Parser) DefaultFilters() (include, exclude string) {
	if p == nil {
		return "", ""
	}
	return p.include, p.exclude
}

var defaultParser atomic.Pointer[Parser]

func init() {
	defaultParser.Store(New(nil, nil))
}

// Default 返回当前的全局默认 Parser 实例。
func Default() *Parser {
	if p := defaultParser.Load(); p != nil {
		return p
	}
	return New(nil, nil)
}

// SetDefault 原子替换全局默认 Parser 实例（传 nil 时重置为默认配置实例）。
func SetDefault(p *Parser) {
	if p == nil {
		p = New(nil, nil)
	}
	defaultParser.Store(p)
}

// Init 使用指定客户端与配置初始化默认 Parser，并重新加载本地标题解析补丁规则。
func Init(client HTTPClient, cfg *conf.RssParserConfig) {
	SetDefault(New(client, cfg))
	InitTitleRules()
}

// Analyse 使用默认 Parser 对种子输入执行多源聚合解析。
func Analyse(ctx context.Context, in AnalyseInput) (*AnalyseResult, error) {
	return Default().Analyse(ctx, in)
}

// SearchURL 使用默认 Parser 生成 TMDB 搜索 URL。
func SearchURL(keyword string) string {
	return Default().SearchURL(keyword)
}

// InfoURL 使用默认 Parser 生成 TMDB 详情 URL。
func InfoURL(showID int, language string) string {
	return Default().InfoURL(showID, language)
}
