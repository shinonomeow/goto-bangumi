package network

import (
	"crypto/tls"
	"net/http"
	"time"

	"goto-bangumi/internal/conf"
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
	proxyCfg       *conf.ProxyConfig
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
func WithProxy(cfg *conf.ProxyConfig) Option {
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
