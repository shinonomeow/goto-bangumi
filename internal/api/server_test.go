package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func TestServer_ServesWebUIAndIsolatesAPI(t *testing.T) {
	webFS := fstest.MapFS{
		"index.html": {
			Data: []byte("<!doctype html><html><body>AutoBangumi</body></html>"),
		},
		"assets/app.js": {
			Data: []byte("console.log('ok');"),
		},
	}

	srv := NewServer(7892, webFS)

	// 访问根路径应返回前端 index.html
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "AutoBangumi") {
		t.Errorf("GET / body = %q, want index.html content", rec.Body.String())
	}

	// 访问构建后的静态资源应正常返回
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /assets/app.js status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "console.log('ok');" {
		t.Errorf("GET /assets/app.js body = %q, want js content", rec.Body.String())
	}

	// 未注册的 /api/ 路径应返回 404，不能落入静态文件服务
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/unknown status = %d, want 404", rec.Code)
	}
}

func TestServer_NilWebUIFS(t *testing.T) {
	srv := NewServer(0, nil)
	if srv.httpServer.Addr != ":7892" {
		t.Errorf("default addr = %q, want :7892", srv.httpServer.Addr)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET / with nil webuiFS status = %d, want 404", rec.Code)
	}
}

// pipeListener 使用内存通道模拟 net.Listener，无需绑定系统端口即可验证 Serve 与优雅关闭流程。
type pipeListener struct {
	ch        chan net.Conn
	closeOnce sync.Once
	closed    chan struct{}
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7892}
}

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.ch <- server:
		return client, nil
	case <-l.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

func TestServer_GracefulShutdown(t *testing.T) {
	webFS := fstest.MapFS{
		"index.html": {Data: []byte("ok")},
	}
	srv := NewServer(7892, webFS)
	ln := newPipeListener()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.serve(ctx, ln)
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: ln.DialContext,
		},
	}
	resp, err := client.Get("http://127.0.0.1:7892/")
	if err != nil {
		cancel()
		t.Fatalf("GET / error = %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Errorf("serve() error after cancel = %v, want nil", err)
	}
}
