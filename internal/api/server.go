package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"
)

const (
	defaultPort       = 7892
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

// Server 负责托管后端 API 与内嵌前端静态资源。
type Server struct {
	mux        *http.ServeMux
	httpServer *http.Server
}

// NewServer 创建 HTTP 服务器。
// port 小于等于 0 时回退为默认端口 7892；webuiFS 为 nil 时不挂载前端静态资源。
func NewServer(port int, webuiFS fs.FS) *Server {
	if port <= 0 {
		port = defaultPort
	}

	mux := http.NewServeMux()
	// 未匹配的 /api/ 路径直接返回 404，避免落入前端静态文件路由
	mux.HandleFunc("/api/", http.NotFound)

	if webuiFS != nil {
		mux.Handle("/", http.FileServerFS(webuiFS))
	}

	return &Server{
		mux: mux,
		httpServer: &http.Server{
			Addr:              fmt.Sprintf(":%d", port),
			Handler:           mux,
			ReadHeaderTimeout: readHeaderTimeout,
		},
	}
}

// Handler 返回内部 HTTP Handler，便于测试。
func (s *Server) Handler() http.Handler {
	return s.mux
}

// Mux 返回底层 ServeMux，便于注册业务 API 路由。
func (s *Server) Mux() *http.ServeMux {
	return s.mux
}

// Run 阻塞启动 HTTP 服务，并在 ctx 取消时优雅关闭。
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.httpServer.Addr, err)
	}
	return s.serve(ctx, ln)
}

func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	slog.Info("[api] HTTP 服务已启动", "addr", ln.Addr().String())

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := s.httpServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("[api] HTTP 服务关闭失败", "error", err)
		}
	}()

	err := s.httpServer.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		<-shutdownDone
		slog.Info("[api] HTTP 服务已停止")
		return nil
	}
	return err
}
