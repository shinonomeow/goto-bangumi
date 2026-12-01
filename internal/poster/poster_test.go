package poster

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"goto-bangumi/internal/network"
)

// minimalPNG 合法的 PNG 文件头，足以通过 http.DetectContentType 的 image/png 校验
var minimalPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
}

func newTestClient(t *testing.T, fn network.RoundTripFunc) *network.Client {
	t.Helper()
	client, err := network.New(
		network.WithTransport(fn),
		network.WithPerHostLimit(0, 0, 0),
		network.WithRetry(0, 0, 0),
	)
	if err != nil {
		t.Fatalf("network.New() error = %v", err)
	}
	return client
}

func TestStore_LoadDownloadAndDiskHit(t *testing.T) {
	var hits atomic.Int32
	client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(minimalPNG)),
		}, nil
	})

	dir := t.TempDir()
	store := NewStore(client, dir)
	posterURL := "https://mikanani.me/images/Bangumi/202510/37749647.jpg"

	// 第一次应触发下载并原子落盘
	got, err := store.Load(context.Background(), posterURL)
	if err != nil {
		t.Fatalf("first Load() error = %v", err)
	}
	if !bytes.Equal(got, minimalPNG) {
		t.Fatalf("first Load() bytes mismatch")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// 验证磁盘文件已落盘
	if _, err := os.Stat(store.Path(posterURL)); err != nil {
		t.Fatalf("cached file should exist on disk: %v", err)
	}

	// 第二次应直接命中磁盘，不再发起网络请求
	got2, err := store.Load(context.Background(), posterURL)
	if err != nil {
		t.Fatalf("second Load() error = %v", err)
	}
	if !bytes.Equal(got2, minimalPNG) {
		t.Fatalf("second Load() bytes mismatch")
	}
	if hits.Load() != 1 {
		t.Errorf("hits after cache hit = %d, want 1", hits.Load())
	}
}

func TestStore_RejectsNonImageResponse(t *testing.T) {
	client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader([]byte("<html><body>403 Forbidden</body></html>"))),
		}, nil
	})

	dir := t.TempDir()
	store := NewStore(client, dir)
	posterURL := "https://mikanani.me/images/error.jpg"

	if _, err := store.Load(context.Background(), posterURL); err == nil {
		t.Fatal("Load() should reject HTML error page disguised as 200 OK")
	}

	// 非图片响应绝不能落盘污染缓存
	if _, err := os.Stat(store.Path(posterURL)); !os.IsNotExist(err) {
		t.Errorf("invalid image should not be written to disk, stat err = %v", err)
	}
}

func TestStore_RejectsInvalidURL(t *testing.T) {
	store := NewStore(nil, t.TempDir())
	for _, bad := range []string{"", "../../etc/passwd", "ftp://example.com/a.jpg", "file:///etc/passwd"} {
		if _, err := store.Load(context.Background(), bad); err == nil {
			t.Errorf("Load(%q) expected error, got nil", bad)
		}
	}
}

func TestStore_ConcurrentSingleflight(t *testing.T) {
	var hits atomic.Int32
	gate := make(chan struct{})
	client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		<-gate
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(minimalPNG)),
		}, nil
	})

	store := NewStore(client, t.TempDir())
	posterURL := "https://image.tmdb.org/t/p/w780/test.jpg"

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := store.Load(context.Background(), posterURL)
			if err != nil {
				t.Errorf("concurrent Load() error = %v", err)
				return
			}
			if !bytes.Equal(data, minimalPNG) {
				t.Errorf("concurrent Load() bytes mismatch")
			}
		}()
	}

	close(gate)
	wg.Wait()

	if hits.Load() != 1 {
		t.Errorf("concurrent downloads hit upstream %d times, want 1", hits.Load())
	}
}
