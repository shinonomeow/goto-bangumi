// Package network 提供基于标准库 net/http 的 HTTP 客户端封装，
// 通过可组合的 http.RoundTripper 链提供代理、按站点的并发与速率限制、重试，
// 以及 GET 响应缓存与 singleflight 去重。
package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

// 默认网络配置
const (
	DefaultTimeout            = 30 * time.Second
	DefaultRetries            = 3
	DefaultRetryDelay         = 2 * time.Second
	DefaultRetryMaxDelay      = 10 * time.Second
	DefaultCacheTTL           = 60 * time.Second
	DefaultMaxCacheSize       = 500
	DefaultPerHostConcurrency = 4
	DefaultPerHostQPS         = 5.0
	DefaultPerHostBurst       = 5
	DefaultUserAgent          = "Mozilla/5.0"
)

type options struct {
	proxyCfg       *model.ProxyConfig
	baseTransport  http.RoundTripper
	tlsConfig      *tls.Config
	timeout        time.Duration
	perHostConc    int
	perHostQPS     float64
	perHostBurst   int
	maxRetries     int
	retryBaseDelay time.Duration
	retryMaxDelay  time.Duration
	cacheEnabled   bool
	cacheSize      int
	cacheTTL       time.Duration
	userAgent      string
	headers        map[string]string
}

func defaultOptions() options {
	return options{
		timeout:        DefaultTimeout,
		perHostConc:    DefaultPerHostConcurrency,
		perHostQPS:     DefaultPerHostQPS,
		perHostBurst:   DefaultPerHostBurst,
		maxRetries:     DefaultRetries,
		retryBaseDelay: DefaultRetryDelay,
		retryMaxDelay:  DefaultRetryMaxDelay,
		cacheEnabled:   true,
		cacheSize:      DefaultMaxCacheSize,
		cacheTTL:       DefaultCacheTTL,
		userAgent:      DefaultUserAgent,
	}
}

// Option 用于配置 Client 的函数式选项。
type Option func(*options)

// WithProxy 配置 HTTP/HTTPS/SOCKS5 代理。
func WithProxy(cfg *model.ProxyConfig) Option {
	return func(o *options) {
		o.proxyCfg = cfg
	}
}

// WithTimeout 配置单次请求超时时间。
func WithTimeout(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.timeout = d
		}
	}
}

// WithPerHostLimit 配置单个站点的最大并发数与 QPS 限速；任一项 <= 0 表示该项放开不限制。
func WithPerHostLimit(maxConcurrency int, qps float64, burst int) Option {
	return func(o *options) {
		o.perHostConc = maxConcurrency
		o.perHostQPS = qps
		o.perHostBurst = burst
	}
}

// WithRetry 配置重试次数与退避间隔（maxRetries <= 0 表示关闭重试）。
func WithRetry(maxRetries int, baseDelay, maxDelay time.Duration) Option {
	return func(o *options) {
		o.maxRetries = maxRetries
		o.retryBaseDelay = baseDelay
		o.retryMaxDelay = maxDelay
	}
}

// WithCache 开启并配置 GET 响应内存缓存。
func WithCache(maxSize int, ttl time.Duration) Option {
	return func(o *options) {
		o.cacheEnabled = true
		o.cacheSize = maxSize
		o.cacheTTL = ttl
	}
}

// WithNoCache 关闭 GET 响应内存缓存。
func WithNoCache() Option {
	return func(o *options) {
		o.cacheEnabled = false
	}
}

// WithUserAgent 配置默认 User-Agent（空字符串表示不自动附加）。
func WithUserAgent(ua string) Option {
	return func(o *options) {
		o.userAgent = ua
	}
}

// WithHeader 配置默认请求头（仅在请求未显式设置该头时附加，key 或 value 为空时忽略）。
func WithHeader(key, value string) Option {
	return func(o *options) {
		if key == "" || value == "" {
			return
		}
		if o.headers == nil {
			o.headers = make(map[string]string)
		}
		o.headers[key] = value
	}
}

// WithTLSConfig 配置底层 TLS 参数（未传 WithTransport 时生效）。
func WithTLSConfig(cfg *tls.Config) Option {
	return func(o *options) {
		o.tlsConfig = cfg
	}
}

// WithTransport 注入自定义底层 http.RoundTripper（常用于测试或扩展传输层）。
func WithTransport(rt http.RoundTripper) Option {
	return func(o *options) {
		o.baseTransport = rt
	}
}

// Client 封装支持代理、按站点限流、重试与 GET 缓存/去重的 HTTP 客户端。
type Client struct {
	httpClient *http.Client
	timeout    time.Duration
	cache      *MemoryCache
	sf         singleflight.Group
}

// New 根据选项创建 Client 实例；默认开启按站点并发与速率限制。
func New(opts ...Option) (*Client, error) {
	cfg := defaultOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	base := cfg.baseTransport
	if base == nil {
		tr := cloneDefaultTransport()
		if cfg.perHostConc > 0 {
			tr.MaxConnsPerHost = cfg.perHostConc
			tr.MaxIdleConnsPerHost = cfg.perHostConc
		}
		if cfg.tlsConfig != nil {
			tr.TLSClientConfig = cfg.tlsConfig.Clone()
		}

		proxyURL, err := ParseProxyURL(cfg.proxyCfg)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy config: %w", err)
		}
		if proxyURL != nil {
			tr.Proxy = http.ProxyURL(proxyURL)
			slog.Info("[network] proxy configured", "scheme", proxyURL.Scheme, "host", proxyURL.Host)
		}
		base = tr
	}

	// 由内向外组装 RoundTripper 链：base -> header -> hostLimit -> retry
	var rt http.RoundTripper = base
	if cfg.userAgent != "" || len(cfg.headers) > 0 {
		rt = &headerTransport{
			base:      rt,
			userAgent: cfg.userAgent,
			headers:   maps.Clone(cfg.headers),
		}
	}
	rt = newHostLimitTransport(rt, cfg.perHostQPS, cfg.perHostBurst)
	rt = newRetryTransport(rt, cfg.maxRetries, cfg.retryBaseDelay, cfg.retryMaxDelay)

	var cache *MemoryCache
	if cfg.cacheEnabled {
		cache = NewMemoryCache(cfg.cacheSize, cfg.cacheTTL)
	}

	return &Client{
		httpClient: &http.Client{
			Transport: rt,
			Timeout:   cfg.timeout,
		},
		timeout: cfg.timeout,
		cache:   cache,
	}, nil
}

var defaultClient atomic.Pointer[Client]

// Default 返回全局默认 Client（按需惰性初始化，类似标准库 slog.Default）。
func Default() *Client {
	if c := defaultClient.Load(); c != nil {
		return c
	}
	c, err := New()
	if err != nil {
		panic(fmt.Sprintf("network: init default client: %v", err))
	}
	if defaultClient.CompareAndSwap(nil, c) {
		return c
	}
	c.Close()
	return defaultClient.Load()
}

// SetDefault 原子替换全局默认 Client，并关闭旧客户端的空闲连接。
func SetDefault(c *Client) {
	if c == nil {
		return
	}
	if old := defaultClient.Swap(c); old != nil && old != c {
		old.Close()
	}
}

// HTTPClient 返回底层的标准 *http.Client。
func (c *Client) HTTPClient() *http.Client {
	return c.httpClient
}

// Do 执行标准 HTTP 请求。
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.httpClient.Do(req)
}

// Close 关闭底层空闲连接。
func (c *Client) Close() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// Get 执行带内存缓存和 singleflight 去重的 HTTP GET 请求。
// 调用方 ctx 取消返回 ctx.Err()；传输失败或非 2xx 状态码返回 *apperrors.NetworkError。
func (c *Client) Get(ctx context.Context, rawURL string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if c.cache != nil {
		if data, ok := c.cache.Get(rawURL); ok {
			slog.Debug("[network] cache hit", "url", rawURL)
			return data, nil
		}
	}

	// 使用 DoChan 脱离单个调用方的取消信号，避免请求 A 取消误杀等待同一 URL 的请求 B
	ch := c.sf.DoChan(rawURL, func() (any, error) {
		reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
		defer cancel()

		body, err := c.fetch(reqCtx, rawURL)
		if err != nil {
			return nil, err
		}
		if c.cache != nil {
			c.cache.Set(rawURL, body, 0)
		}
		return body, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return bytes.Clone(res.Val.([]byte)), nil
	}
}

func (c *Client) fetch(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("create GET request: %w", err)}
	}
	return c.doAndRead(ctx, req)
}

// GetJSON 执行 GET 请求并将 JSON 响应反序列化到 dst。
func (c *Client) GetJSON(ctx context.Context, rawURL string, dst any) error {
	body, err := c.Get(ctx, rawURL)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return &apperrors.ParseError{Err: fmt.Errorf("decode JSON from %s: %w", rawURL, err)}
	}
	return nil
}

// PostForm 发送 application/x-www-form-urlencoded POST 请求。
func (c *Client) PostForm(ctx context.Context, rawURL string, fields map[string]string) ([]byte, error) {
	form := url.Values{}
	for k, v := range fields {
		form.Set(k, v)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("create POST form request: %w", err)}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.doAndRead(ctx, req)
}

// PostMultipart 发送包含表单字段和文件的 multipart/form-data POST 请求。
func (c *Client) PostMultipart(ctx context.Context, rawURL string, fields map[string]string, files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return nil, fmt.Errorf("write multipart field %q: %w", k, err)
		}
	}
	for name, content := range files {
		part, err := writer.CreateFormFile(name, name)
		if err != nil {
			return nil, fmt.Errorf("create multipart file %q: %w", name, err)
		}
		if _, err := part.Write(content); err != nil {
			return nil, fmt.Errorf("write multipart file %q: %w", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("create POST multipart request: %w", err)}
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return c.doAndRead(ctx, req)
}

func (c *Client) doAndRead(ctx context.Context, req *http.Request) ([]byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("%s %s failed: %w", req.Method, req.URL, err)}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &apperrors.NetworkError{
			Err:        fmt.Errorf("read response body: %w", err),
			StatusCode: resp.StatusCode,
		}
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &apperrors.NetworkError{
			Err:        fmt.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status),
			StatusCode: resp.StatusCode,
		}
	}

	return body, nil
}
