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

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/logger"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/poster"
	"goto-bangumi/internal/rss"
)

const (
	defaultPort       = 7892
	defaultVersion    = "0.1.0"
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

// ProgramController 抽象后台运行管理器的控制能力，便于 API 层解耦与单测替换。
type ProgramController interface {
	IsRunning() bool
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Reload(ctx context.Context) error
	CheckDownloader(ctx context.Context) error
	RefreshAllRSS(ctx context.Context) error
	RefreshRSS(ctx context.Context, feed *model.RSSFeed) error
	DeleteDownloads(ctx context.Context, hashes []string) error
	SubmitDownload(ctx context.Context, torrent *model.Torrent) error
	RetryTorrent(ctx context.Context, link string) error
	CancelTorrent(ctx context.Context, link string)
	CancelAnimeTorrents(ctx context.Context, ids []uint)
}

// Option 配置 Server 的可选依赖。
type Option func(*Server)

// WithDB 注入数据库实例。
func WithDB(db *database.DB) Option {
	return func(s *Server) { s.db = db }
}

// WithProgram 注入后台程序控制器。
func WithProgram(p ProgramController) Option {
	return func(s *Server) { s.program = p }
}

// WithPosterStore 注入海报缓存实例。
func WithPosterStore(store *poster.Store) Option {
	return func(s *Server) { s.posterStore = store }
}

// WithConfigStore 注入配置读取与更新回调（默认使用 internal/conf）。
func WithConfigStore(get func() *conf.Config, update func(func(*conf.Config)) error) Option {
	return func(s *Server) {
		if get != nil {
			s.getConfig = get
		}
		if update != nil {
			s.updateConfig = update
		}
	}
}

// WithLogStore 注入日志读取与清空回调（默认使用 internal/logger）。
func WithLogStore(read func() (string, error), clear func() error) Option {
	return func(s *Server) {
		if read != nil {
			s.readLog = read
		}
		if clear != nil {
			s.clearLog = clear
		}
	}
}

// WithTestNotifier 注入测试通知回调（默认使用 internal/notification.SendTest）。
func WithTestNotifier(fn func(ctx context.Context, cfg *conf.NotificationConfig) error) Option {
	return func(s *Server) {
		if fn != nil {
			s.testNotify = fn
		}
	}
}

// WithRSSClient 注入 RSS 客户端（默认动态委托给 network.Default()，以跟随代理热重载）。
func WithRSSClient(client *rss.Client) Option {
	return func(s *Server) {
		if client != nil {
			s.rssClient = client
		}
	}
}

// WithTorrentAnalyser 注入种子元信息解析回调（默认使用 parser.Analyse）。
func WithTorrentAnalyser(fn func(ctx context.Context, in parser.AnalyseInput) (parser.AnalyseResult, error)) Option {
	return func(s *Server) {
		if fn != nil {
			s.analyseTorrent = fn
		}
	}
}

// WithShutdown 注入优雅关闭主进程的回调。
func WithShutdown(fn func()) Option {
	return func(s *Server) { s.shutdown = fn }
}

// WithVersion 设置返回给前端的版本号。
func WithVersion(version string) Option {
	return func(s *Server) {
		if version != "" {
			s.version = version
		}
	}
}

// Server 负责托管后端 API 与内嵌前端静态资源。
type Server struct {
	mux        *http.ServeMux
	httpServer *http.Server

	auth         *authManager
	db           *database.DB
	program      ProgramController
	posterStore  *poster.Store
	getConfig    func() *conf.Config
	updateConfig func(func(*conf.Config)) error
	readLog      func() (string, error)
	clearLog     func() error
	testNotify     func(ctx context.Context, cfg *conf.NotificationConfig) error
	analyseTorrent func(ctx context.Context, in parser.AnalyseInput) (parser.AnalyseResult, error)
	rssClient      *rss.Client
	shutdown       func()
	version        string
}

// defaultNetworkGetter 将每次请求动态委托给 network.Default()，使常驻 Server 自动感知热重载后的代理配置。
type defaultNetworkGetter struct{}

func (defaultNetworkGetter) Get(ctx context.Context, url string) ([]byte, error) {
	return network.Default().Get(ctx, url)
}

// NewServer 创建 HTTP 服务器并注册业务 API 与前端静态资源路由。
// port 小于等于 0 时回退为默认端口 7892；webuiFS 为 nil 时不挂载前端静态资源。
func NewServer(port int, webuiFS fs.FS, opts ...Option) *Server {
	if port <= 0 {
		port = defaultPort
	}

	mux := http.NewServeMux()
	s := &Server{
		mux:            mux,
		auth:           newAuthManager(),
		posterStore:    poster.Default(),
		getConfig:      conf.Get,
		updateConfig:   conf.Update,
		readLog:        logger.ReadLog,
		clearLog:       logger.ClearLog,
		testNotify:     notification.SendTest,
		analyseTorrent: parser.Analyse,
		rssClient:      rss.NewClient(defaultNetworkGetter{}),
		version:        defaultVersion,
		httpServer: &http.Server{
			Addr:              fmt.Sprintf(":%d", port),
			Handler:           mux,
			ReadHeaderTimeout: readHeaderTimeout,
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	s.registerRoutes(webuiFS)
	return s
}

func (s *Server) requireDB(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.db == nil {
			writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireProgram(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.program == nil {
			writeError(w, http.StatusNotAcceptable, "Program manager not available", "后台程序管理器未初始化")
			return
		}
		next(w, r)
	}
}

func (s *Server) registerRoutes(webuiFS fs.FS) {
	// 未匹配的 /api/ 路径直接返回 404，避免落入前端静态文件路由
	s.mux.HandleFunc("/api/", http.NotFound)

	// 1. 认证（仅密码，存储在配置中）
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("GET /api/v1/auth/refresh_token", s.requireAuth(s.handleRefreshToken))
	s.mux.HandleFunc("GET /api/v1/auth/logout", s.requireAuth(s.handleLogout))
	s.mux.HandleFunc("POST /api/v1/auth/update", s.requireAuth(s.handleUpdatePassword))

	// 2. 程序控制与状态检查
	s.mux.HandleFunc("GET /api/v1/status", s.requireAuth(s.handleProgramStatus))
	s.mux.HandleFunc("GET /api/v1/start", s.requireAuth(s.requireProgram(s.handleProgramStart)))
	s.mux.HandleFunc("GET /api/v1/stop", s.requireAuth(s.requireProgram(s.handleProgramStop)))
	s.mux.HandleFunc("GET /api/v1/restart", s.requireAuth(s.requireProgram(s.handleProgramRestart)))
	s.mux.HandleFunc("GET /api/v1/shutdown", s.requireAuth(s.handleProgramShutdown))
	s.mux.HandleFunc("GET /api/v1/check/downloader", s.requireAuth(s.handleCheckDownloader))

	// 3. 日志
	s.mux.HandleFunc("GET /api/v1/log", s.requireAuth(s.handleGetLog))
	s.mux.HandleFunc("GET /api/v1/log/clear", s.requireAuth(s.handleClearLog))

	// 4. 配置
	s.mux.HandleFunc("GET /api/v1/config/get", s.requireAuth(s.handleGetConfig))
	s.mux.HandleFunc("PATCH /api/v1/config/update", s.requireAuth(s.handleUpdateConfig))
	s.mux.HandleFunc("POST /api/v1/config/test_notify", s.requireAuth(s.handleTestNotification))

	// 5. RSS 订阅管理
	s.mux.HandleFunc("GET /api/v1/rss", s.requireAuth(s.requireDB(s.handleListRSS)))
	s.mux.HandleFunc("POST /api/v1/rss/add", s.requireAuth(s.requireDB(s.handleAddRSS)))
	s.mux.HandleFunc("PATCH /api/v1/rss/update/{rss_id}", s.requireAuth(s.requireDB(s.handleUpdateRSS)))
	s.mux.HandleFunc("DELETE /api/v1/rss/delete/{rss_id}", s.requireAuth(s.requireDB(s.handleDeleteRSS)))
	s.mux.HandleFunc("POST /api/v1/rss/delete/many", s.requireAuth(s.requireDB(s.handleDeleteRSSMany)))
	s.mux.HandleFunc("PATCH /api/v1/rss/disable/{rss_id}", s.requireAuth(s.requireDB(s.handleDisableRSS)))
	s.mux.HandleFunc("POST /api/v1/rss/disable/many", s.requireAuth(s.requireDB(s.handleDisableRSSMany)))
	s.mux.HandleFunc("POST /api/v1/rss/enable/many", s.requireAuth(s.requireDB(s.handleEnableRSSMany)))
	s.mux.HandleFunc("GET /api/v1/rss/refresh/all", s.requireAuth(s.requireProgram(s.handleRefreshAllRSS)))
	s.mux.HandleFunc("GET /api/v1/rss/refresh/{rss_id}", s.requireAuth(s.requireDB(s.requireProgram(s.handleRefreshRSS))))
	s.mux.HandleFunc("GET /api/v1/rss/torrent/{rss_id}", s.requireAuth(s.requireDB(s.handleGetRSSTorrents)))
	s.mux.HandleFunc("POST /api/v1/rss/analysis", s.requireAuth(s.handleAnalysisRSS))
	s.mux.HandleFunc("POST /api/v1/rss/collect", s.requireAuth(s.requireDB(s.requireProgram(s.handleCollectRSS))))
	s.mux.HandleFunc("POST /api/v1/rss/subscribe", s.requireAuth(s.requireDB(s.handleSubscribeRSS)))

	// 6. 番剧管理与海报服务
	s.mux.HandleFunc("GET /api/v1/bangumi/get/all", s.requireAuth(s.requireDB(s.handleGetAllBangumi)))
	s.mux.HandleFunc("GET /api/v1/bangumi/get/{id}", s.requireAuth(s.requireDB(s.handleGetBangumi)))
	s.mux.HandleFunc("PATCH /api/v1/bangumi/update/{id}", s.requireAuth(s.requireDB(s.handleUpdateBangumi)))
	s.mux.HandleFunc("DELETE /api/v1/bangumi/delete/many", s.requireAuth(s.requireDB(s.handleDeleteBangumiMany)))
	s.mux.HandleFunc("DELETE /api/v1/bangumi/delete/{id}", s.requireAuth(s.requireDB(s.handleDeleteBangumi)))
	s.mux.HandleFunc("DELETE /api/v1/bangumi/disable/many", s.requireAuth(s.requireDB(s.handleDisableBangumiMany)))
	s.mux.HandleFunc("DELETE /api/v1/bangumi/disable/{id}", s.requireAuth(s.requireDB(s.handleDisableBangumi)))
	s.mux.HandleFunc("GET /api/v1/bangumi/enable/{id}", s.requireAuth(s.requireDB(s.handleEnableBangumi)))
	s.mux.HandleFunc("GET /api/v1/bangumi/reset/all", s.requireAuth(s.requireDB(s.handleResetAllBangumi)))
	s.mux.HandleFunc("GET /api/v1/bangumi/refresh/poster/all", s.requireAuth(s.requireDB(s.handleRefreshPosters)))
	s.mux.HandleFunc("GET /api/v1/bangumi/posters/{id}", s.requireAuth(s.handleGetPoster))

	// 7. 种子管理
	s.mux.HandleFunc("GET /api/v1/torrent/get_all", s.requireAuth(s.requireDB(s.handleGetAllTorrents)))
	s.mux.HandleFunc("POST /api/v1/torrent/download", s.requireAuth(s.requireDB(s.requireProgram(s.handleDownloadTorrent))))
	s.mux.HandleFunc("POST /api/v1/torrent/retry", s.requireAuth(s.requireProgram(s.handleRetryTorrent)))
	s.mux.HandleFunc("POST /api/v1/torrent/delete", s.requireAuth(s.requireDB(s.handleDeleteTorrent)))
	s.mux.HandleFunc("POST /api/v1/torrent/disable", s.requireAuth(s.requireDB(s.handleDisableTorrent)))

	if webuiFS != nil {
		s.mux.Handle("/", http.FileServerFS(webuiFS))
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
