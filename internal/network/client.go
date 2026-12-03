// Package network 提供基于标准库 net/http 的 HTTP 客户端封装，
// 通过可组合的 http.RoundTripper 链提供代理、按站点的并发与速率限制、重试，
// 以及 GET 响应缓存与 singleflight 去重。
package network

import (
	"bytes"
	"context"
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
)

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
// 调用方 ctx 取消返回 ctx.Err()；其余错误按 errors.go 的约定打 Kind 标签。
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
			// reqCtx 脱离了调用方取消信号，它结束只可能是 Client 自身超时，属于暂时性故障
			if reqCtx.Err() != nil {
				return nil, apperrors.Mark(fmt.Errorf("GET %s: timeout after %s: %w", rawURL, c.timeout, err), apperrors.ErrTransient)
			}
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
		return nil, fmt.Errorf("create GET request: %w", err)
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
		return fmt.Errorf("decode JSON from %s: %w", rawURL, err)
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
		return nil, fmt.Errorf("create POST form request: %w", err)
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
		return nil, fmt.Errorf("create POST multipart request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return c.doAndRead(ctx, req)
}

func (c *Client) doAndRead(ctx context.Context, req *http.Request) ([]byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// http.Client.Do 返回的 *url.Error 已包含 method 和 URL
		return nil, TransportError(ctx, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, TransportError(ctx, fmt.Errorf("%s %s: read response body: %w", req.Method, req.URL.Redacted(), err))
	}

	if err := CheckStatus(req, resp.StatusCode); err != nil {
		return nil, err
	}

	return body, nil
}
