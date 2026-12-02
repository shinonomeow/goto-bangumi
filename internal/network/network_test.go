package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/conf"
)

func mockResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestParseProxyURL(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *conf.ProxyConfig
		want    string
		wantNil bool
		wantErr bool
	}{
		{
			name:    "nil配置返回nil",
			cfg:     nil,
			wantNil: true,
		},
		{
			name: "未启用返回nil",
			cfg: &conf.ProxyConfig{
				Enable: false,
				Type:   "http",
				Host:   "127.0.0.1",
				Port:   7890,
			},
			wantNil: true,
		},
		{
			name: "标准HTTP代理",
			cfg: &conf.ProxyConfig{
				Enable: true,
				Type:   "http",
				Host:   "127.0.0.1",
				Port:   7890,
			},
			want: "http://127.0.0.1:7890",
		},
		{
			name: "带前缀Host与含特殊字符密码的SOCKS5代理",
			cfg: &conf.ProxyConfig{
				Enable:   true,
				Type:     "SOCKS5",
				Host:     "socks5://127.0.0.1/",
				Port:     1080,
				Username: "user",
				Password: "p@ss:w/rd#1",
			},
			want: "socks5://user:p%40ss%3Aw%2Frd%231@127.0.0.1:1080",
		},
		{
			name: "IPv6主机",
			cfg: &conf.ProxyConfig{
				Enable: true,
				Type:   "http",
				Host:   "::1",
				Port:   7890,
			},
			want: "http://[::1]:7890",
		},
		{
			name: "不支持的协议",
			cfg: &conf.ProxyConfig{
				Enable: true,
				Type:   "ftp",
				Host:   "127.0.0.1",
				Port:   21,
			},
			wantErr: true,
		},
		{
			name: "非法端口",
			cfg: &conf.ProxyConfig{
				Enable: true,
				Type:   "http",
				Host:   "127.0.0.1",
				Port:   0,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := ParseProxyURL(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseProxyURL() err = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if tt.wantNil {
				if u != nil {
					t.Fatalf("ParseProxyURL() = %v, want nil", u)
				}
				return
			}
			if u == nil || u.String() != tt.want {
				t.Errorf("ParseProxyURL() = %v, want %q", u, tt.want)
			}
		})
	}
}

func TestPerHostRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int32
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			hits.Add(1)
			return mockResponse(http.StatusOK, "ok"), nil
		})

		// 每秒 2 次请求（每 500ms 1 个令牌），burst=1
		client, err := New(
			WithTransport(rt),
			WithPerHostLimit(4, 2, 1),
			WithRetry(0, 0, 0),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		start := time.Now()
		for i := range 3 {
			url := "https://api.themoviedb.org/3/tv/" + string(rune('1'+i))
			if _, err := client.Get(context.Background(), url); err != nil {
				t.Fatalf("Get() error = %v", err)
			}
		}
		elapsed := time.Since(start)

		// 第 1 次立即执行，第 2 次等 500ms，第 3 次再等 500ms，合计 1s
		if elapsed < time.Second {
			t.Errorf("elapsed = %v, want >= 1s under 2 QPS burst 1", elapsed)
		}
		if hits.Load() != 3 {
			t.Errorf("hits = %d, want 3", hits.Load())
		}
	})
}

func TestPerHostLimit_DifferentHostsIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return mockResponse(http.StatusOK, req.URL.Host), nil
		})

		// 每个站点 1 QPS（burst=1），不同站点各自独立限速
		client, err := New(
			WithTransport(rt),
			WithPerHostLimit(4, 1, 1),
			WithRetry(0, 0, 0),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		start := time.Now()
		// 消耗掉 hostA 的 burst 令牌
		if _, err := client.Get(context.Background(), "https://hosta.example.com/1"); err != nil {
			t.Fatalf("hostA Get() error = %v", err)
		}
		// hostB 应立即执行，不受 hostA 限速影响
		body, err := client.Get(context.Background(), "https://hostb.example.com/1")
		if err != nil {
			t.Fatalf("hostB Get() error = %v", err)
		}
		if string(body) != "hostb.example.com" {
			t.Errorf("body = %q, want %q", body, "hostb.example.com")
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Errorf("elapsed = %v, want 0 (different hosts should not block each other)", elapsed)
		}
	})
}

func TestRetryTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			n := attempts.Add(1)
			if n == 1 {
				return mockResponse(http.StatusServiceUnavailable, "busy"), nil
			}
			if n == 2 {
				resp := mockResponse(http.StatusTooManyRequests, "rate limited")
				resp.Header.Set("Retry-After", "3")
				return resp, nil
			}
			return mockResponse(http.StatusOK, "recovered"), nil
		})

		client, err := New(
			WithTransport(rt),
			WithPerHostLimit(0, 0, 0),
			WithRetry(3, time.Second, 10*time.Second),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		start := time.Now()
		body, err := client.Get(context.Background(), "https://mikanani.me/rss")
		if err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		if string(body) != "recovered" {
			t.Errorf("body = %q, want %q", body, "recovered")
		}
		if attempts.Load() != 3 {
			t.Errorf("attempts = %d, want 3", attempts.Load())
		}
		// 第 1 次失败等 1s，第 2 次 429 按 Retry-After 等 3s，总计 4s（虚拟时钟 0ms 完成）
		if elapsed := time.Since(start); elapsed != 4*time.Second {
			t.Errorf("elapsed = %v, want 4s", elapsed)
		}
	})
}

func TestRetry_DoesNotRetry4xxOrCanceled(t *testing.T) {
	t.Run("401不重试并标记为ErrConfig", func(t *testing.T) {
		var attempts atomic.Int32
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			return mockResponse(http.StatusUnauthorized, "unauthorized"), nil
		})

		client, err := New(
			WithTransport(rt),
			WithPerHostLimit(0, 0, 0),
			WithRetry(3, time.Second, 5*time.Second),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		_, err = client.Get(context.Background(), "https://api.themoviedb.org/3/tv/1")
		if !errors.Is(err, apperrors.ErrConfig) || apperrors.IsRetryable(err) {
			t.Fatalf("err = %v, want ErrConfig and not retryable", err)
		}
		if attempts.Load() != 1 {
			t.Errorf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("ctx取消原样返回不打标签", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		client, err := New(WithTransport(RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			t.Fatal("should not reach transport when ctx is already canceled")
			return nil, nil
		})))
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		_, err = client.Get(ctx, "https://mikanani.me/rss")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if apperrors.IsRetryable(err) {
			t.Errorf("canceled error should not be retryable")
		}
	})
}

func TestClient_ErrorKind(t *testing.T) {
	tests := []struct {
		name      string
		rt        RoundTripFunc
		kind      error // 期望的 Kind，nil 表示不打任何标签
		retryable bool
	}{
		{
			name: "传输失败为Transient",
			rt: func(req *http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			},
			kind:      apperrors.ErrTransient,
			retryable: true,
		},
		{
			name: "5xx为Transient",
			rt: func(req *http.Request) (*http.Response, error) {
				return mockResponse(http.StatusBadGateway, "bad gateway"), nil
			},
			kind:      apperrors.ErrTransient,
			retryable: true,
		},
		{
			name: "429为Transient",
			rt: func(req *http.Request) (*http.Response, error) {
				return mockResponse(http.StatusTooManyRequests, "slow down"), nil
			},
			kind:      apperrors.ErrTransient,
			retryable: true,
		},
		{
			name: "403为Config",
			rt: func(req *http.Request) (*http.Response, error) {
				return mockResponse(http.StatusForbidden, "forbidden"), nil
			},
			kind: apperrors.ErrConfig,
		},
		{
			name: "404为NotFound",
			rt: func(req *http.Request) (*http.Response, error) {
				return mockResponse(http.StatusNotFound, "not found"), nil
			},
			kind: apperrors.ErrNotFound,
		},
		{
			name: "409不打标签",
			rt: func(req *http.Request) (*http.Response, error) {
				return mockResponse(http.StatusConflict, "conflict"), nil
			},
		},
	}
	kinds := []error{apperrors.ErrTransient, apperrors.ErrConfig, apperrors.ErrNotFound, apperrors.ErrInvalid, apperrors.ErrUnavailable}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := New(
				WithTransport(tt.rt),
				WithPerHostLimit(0, 0, 0),
				WithRetry(0, time.Millisecond, time.Millisecond),
				WithNoCache(),
			)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}

			_, err = client.PostForm(context.Background(), "http://127.0.0.1:8080/api", nil)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			for _, k := range kinds {
				if want := k == tt.kind; errors.Is(err, k) != want {
					t.Errorf("errors.Is(err, %v) = %v, want %v (err=%v)", k, !want, want, err)
				}
			}
			if got := apperrors.IsRetryable(err); got != tt.retryable {
				t.Errorf("IsRetryable = %v, want %v", got, tt.retryable)
			}
		})
	}
}

func TestSingleflight_CancelIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int32
		release := make(chan struct{})
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			hits.Add(1)
			<-release
			return mockResponse(http.StatusOK, "shared-data"), nil
		})

		client, err := New(
			WithTransport(rt),
			WithPerHostLimit(0, 0, 0),
			WithRetry(0, 0, 0),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		ctxA, cancelA := context.WithCancel(context.Background())
		errA := make(chan error, 1)
		resB := make(chan string, 1)
		errB := make(chan error, 1)

		go func() {
			_, err := client.Get(ctxA, "https://mikanani.me/shared")
			errA <- err
		}()
		go func() {
			data, err := client.Get(context.Background(), "https://mikanani.me/shared")
			if err != nil {
				errB <- err
				return
			}
			resB <- string(data)
		}()

		synctest.Wait()
		// 取消调用方 A，不应影响正在等待同一 URL 的调用方 B
		cancelA()
		if err := <-errA; !errors.Is(err, context.Canceled) {
			t.Fatalf("caller A err = %v, want context.Canceled", err)
		}

		close(release)
		select {
		case err := <-errB:
			t.Fatalf("caller B unexpectedly failed: %v", err)
		case body := <-resB:
			if body != "shared-data" {
				t.Errorf("caller B body = %q, want %q", body, "shared-data")
			}
		}

		if hits.Load() != 1 {
			t.Errorf("upstream hits = %d, want 1 (singleflight dedup)", hits.Load())
		}
	})
}

func TestMemoryCache_TTLAndClone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewMemoryCache(2, time.Minute)
		orig := []byte("hello")
		cache.Set("k1", orig, 10*time.Second)

		// 修改原始切片不应污染缓存
		orig[0] = 'X'
		got, ok := cache.Get("k1")
		if !ok || !bytes.Equal(got, []byte("hello")) {
			t.Fatalf("Get(k1) = (%q, %v), want (%q, true)", got, ok, "hello")
		}

		// 超过单条目 TTL 10s（而非默认 60s）后应过期
		time.Sleep(11 * time.Second)
		if _, ok := cache.Get("k1"); ok {
			t.Errorf("k1 should have expired after 10s per-entry TTL")
		}
	})
}

func TestGetJSONAndPostMethods(t *testing.T) {
	rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("User-Agent") != DefaultUserAgent {
			t.Errorf("User-Agent = %q, want %q", req.Header.Get("User-Agent"), DefaultUserAgent)
		}
		// 确保不再硬编码 Accept: application/xml
		if got := req.Header.Get("Accept"); got != "" {
			t.Errorf("unexpected default Accept header = %q", got)
		}

		switch req.URL.Path {
		case "/json":
			return mockResponse(http.StatusOK, `{"id":42,"name":"frieren"}`), nil
		case "/form":
			if err := req.ParseForm(); err != nil {
				t.Fatalf("ParseForm() error = %v", err)
			}
			if req.FormValue("chat_id") != "123" || req.FormValue("text") != "hello" {
				t.Errorf("unexpected form values: %v", req.Form)
			}
			return mockResponse(http.StatusOK, "form-ok"), nil
		case "/multipart":
			if err := req.ParseMultipartForm(1 << 20); err != nil {
				t.Fatalf("ParseMultipartForm() error = %v", err)
			}
			if req.FormValue("caption") != "poster" {
				t.Errorf("caption = %q, want %q", req.FormValue("caption"), "poster")
			}
			f, _, err := req.FormFile("photo")
			if err != nil {
				t.Fatalf("FormFile(photo) error = %v", err)
			}
			defer f.Close()
			data, _ := io.ReadAll(f)
			if !bytes.Equal(data, []byte{0x89, 0x50, 0x4e, 0x47}) {
				t.Errorf("photo bytes = %x, want 89504e47", data)
			}
			return mockResponse(http.StatusOK, "multipart-ok"), nil
		default:
			return mockResponse(http.StatusNotFound, "not found"), nil
		}
	})

	client, err := New(
		WithTransport(rt),
		WithPerHostLimit(0, 0, 0),
		WithRetry(0, 0, 0),
		WithNoCache(),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	var item struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	if err := client.GetJSON(context.Background(), "https://example.com/json", &item); err != nil {
		t.Fatalf("GetJSON() error = %v", err)
	}
	if item.ID != 42 || item.Name != "frieren" {
		t.Errorf("GetJSON() got %+v", item)
	}

	formResp, err := client.PostForm(context.Background(), "https://example.com/form", map[string]string{
		"chat_id": "123",
		"text":    "hello",
	})
	if err != nil || string(formResp) != "form-ok" {
		t.Fatalf("PostForm() = (%q, %v), want (%q, nil)", formResp, err, "form-ok")
	}

	mpResp, err := client.PostMultipart(
		context.Background(),
		"https://example.com/multipart",
		map[string]string{"caption": "poster"},
		map[string][]byte{"photo": {0x89, 0x50, 0x4e, 0x47}},
	)
	if err != nil || string(mpResp) != "multipart-ok" {
		t.Fatalf("PostMultipart() = (%q, %v), want (%q, nil)", mpResp, err, "multipart-ok")
	}
}

func TestWithHeaderAndTLSConfig(t *testing.T) {
	t.Run("WithHeader默认附加且不覆盖显式请求头", func(t *testing.T) {
		var gotAuth, gotUA string
		rt := RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotAuth = req.Header.Get("Authorization")
			gotUA = req.Header.Get("User-Agent")
			return mockResponse(http.StatusOK, "ok"), nil
		})

		client, err := New(
			WithTransport(rt),
			WithUserAgent("goto-bangumi"),
			WithHeader("Authorization", "Bearer secret"),
			WithHeader("X-Empty", ""),
			WithPerHostLimit(0, 0, 0),
			WithRetry(0, 0, 0),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		// 默认请求自动带 Authorization 和 User-Agent
		if _, err := client.Get(context.Background(), "https://example.com/default"); err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		if gotAuth != "Bearer secret" || gotUA != "goto-bangumi" {
			t.Errorf("got Auth=%q UA=%q, want Bearer secret / goto-bangumi", gotAuth, gotUA)
		}

		// 显式设置 Authorization 时不覆盖，且不修改原请求头
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/override", nil)
		if err != nil {
			t.Fatalf("NewRequest() error = %v", err)
		}
		req.Header.Set("Authorization", "Bearer custom")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do() error = %v", err)
		}
		resp.Body.Close()

		if gotAuth != "Bearer custom" {
			t.Errorf("override Auth = %q, want %q", gotAuth, "Bearer custom")
		}
		if req.Header.Get("User-Agent") != "" {
			t.Errorf("original req should not be mutated, got User-Agent=%q", req.Header.Get("User-Agent"))
		}
	})

	t.Run("WithTLSConfig克隆配置到底层Transport", func(t *testing.T) {
		tlsCfg := &tls.Config{InsecureSkipVerify: true}
		client, err := New(
			WithTLSConfig(tlsCfg),
			WithPerHostLimit(0, 0, 0),
			WithRetry(0, 0, 0),
			WithUserAgent(""),
			WithNoCache(),
		)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		defer client.Close()

		// 修改调用方传入的配置不应影响已创建的 Transport
		tlsCfg.InsecureSkipVerify = false
		tr, ok := client.HTTPClient().Transport.(*http.Transport)
		if !ok {
			t.Fatalf("Transport = %T, want *http.Transport", client.HTTPClient().Transport)
		}
		if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
			t.Errorf("TLSClientConfig.InsecureSkipVerify = false, want true")
		}
	})
}
