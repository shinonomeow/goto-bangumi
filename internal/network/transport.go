package network

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// RoundTripFunc 函数适配器，用于测试或自定义 http.RoundTripper。
type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// cloneDefaultTransport 克隆标准库默认 Transport，保留 DialContext、TLS 超时与 HTTP/2 默认调优。
func cloneDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		return dt.Clone()
	}
	return &http.Transport{
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
}

// headerTransport 在请求未设置指定请求头（含默认 User-Agent）时自动附加默认值，不修改原始请求。
type headerTransport struct {
	base      http.RoundTripper
	userAgent string
	headers   map[string]string
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := false
	ensureClone := func() {
		if !cloned {
			req = req.Clone(req.Context())
			cloned = true
		}
	}

	if t.userAgent != "" && req.Header.Get("User-Agent") == "" {
		ensureClone()
		req.Header.Set("User-Agent", t.userAgent)
	}
	for k, v := range t.headers {
		if req.Header.Get(k) == "" {
			ensureClone()
			req.Header.Set(k, v)
		}
	}
	return t.base.RoundTrip(req)
}

// hostLimitTransport 按站点（req.URL.Host）独立控制请求速率，避免触发网站限速。
// 单站点并发连接数直接交由底层 http.Transport.MaxConnsPerHost 控制。
type hostLimitTransport struct {
	base  http.RoundTripper
	qps   float64
	burst int

	mu    sync.Mutex
	hosts map[string]*rate.Limiter
}

func newHostLimitTransport(base http.RoundTripper, qps float64, burst int) http.RoundTripper {
	if qps <= 0 {
		return base
	}
	if burst <= 0 {
		burst = 1
	}
	return &hostLimitTransport{
		base:  base,
		qps:   qps,
		burst: burst,
		hosts: make(map[string]*rate.Limiter),
	}
}

func (t *hostLimitTransport) getLimiter(host string) *rate.Limiter {
	t.mu.Lock()
	defer t.mu.Unlock()

	if l, ok := t.hosts[host]; ok {
		return l
	}
	l := rate.NewLimiter(rate.Limit(t.qps), t.burst)
	t.hosts[host] = l
	return l
}

func (t *hostLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL != nil {
		if err := t.getLimiter(req.URL.Host).Wait(req.Context()); err != nil {
			return nil, err
		}
	}
	return t.base.RoundTrip(req)
}

// retryTransport 对可重放请求在临时网络错误、429 和 5xx 时执行指数退避重试。
// 放在限流层外侧，确保退避等待期间不阻塞同站点其他请求。
type retryTransport struct {
	base       http.RoundTripper
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
}

func newRetryTransport(base http.RoundTripper, maxRetries int, baseDelay, maxDelay time.Duration) http.RoundTripper {
	if maxRetries <= 0 {
		return base
	}
	if baseDelay <= 0 {
		baseDelay = DefaultRetryDelay
	}
	if maxDelay < baseDelay {
		maxDelay = baseDelay * 2
	}
	return &retryTransport{
		base:       base,
		maxRetries: maxRetries,
		baseDelay:  baseDelay,
		maxDelay:   maxDelay,
	}
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	canReplay := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	attempts := 1
	if canReplay {
		attempts += t.maxRetries
	}

	var resp *http.Response
	var err error

	for attempt := range attempts {
		if attempt > 0 && req.GetBody != nil {
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, bodyErr
			}
			req = req.Clone(req.Context())
			req.Body = body
		}

		resp, err = t.base.RoundTrip(req)
		if !shouldRetry(req.Context(), resp, err) || attempt == attempts-1 {
			return resp, err
		}

		wait := t.backoff(attempt, resp)
		if resp != nil && resp.Body != nil {
			// 关闭响应体：Go 1.27 会自动后台排空小响应体复用连接
			_ = resp.Body.Close()
		}

		slog.Warn("[network] retrying request",
			"url", req.URL.String(),
			"attempt", attempt+1,
			"wait", wait,
			"error", err,
		)

		timer := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		case <-timer.C:
		}
	}

	return resp, err
}

func shouldRetry(ctx context.Context, resp *http.Response, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
}

func (t *retryTransport) backoff(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				d := time.Duration(secs) * time.Second
				if d > t.maxDelay {
					return t.maxDelay
				}
				return d
			}
		}
	}
	d := t.baseDelay << attempt
	if d <= 0 || d > t.maxDelay {
		return t.maxDelay
	}
	return d
}
