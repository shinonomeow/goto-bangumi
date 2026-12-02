package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
)

func newTestDB(t *testing.T) *database.DB {
	t.Helper()
	dsn := ":memory:"
	db, err := database.NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func validTestConfig() *conf.Config {
	return &conf.Config{
		Program: conf.ProgramConfig{
			RssTime: 3600,
		},
		Downloader: conf.DownloaderConfig{
			Type:     "mock",
			SavePath: "/downloads",
		},
	}
}

func TestProgramReloadAndGracefulStop(t *testing.T) {
	db := newTestDB(t)

	var cfgMu sync.Mutex
	currentCfg := validTestConfig()

	p := NewProgram(db)
	p.loadConfig = func() *conf.Config {
		cfgMu.Lock()
		defer cfgMu.Unlock()
		cp := *currentCfg
		return &cp
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx)
	}()

	// 1. 正常热重载
	cfgMu.Lock()
	currentCfg.Program.DebugEnable = true
	cfgMu.Unlock()
	if err := p.Reload(context.Background()); err != nil {
		t.Fatalf("Reload with valid config failed: %v", err)
	}

	// 2. 非法配置重载返回错误，但 Program 仍保持运行，可再次重载恢复
	cfgMu.Lock()
	currentCfg.Proxy = conf.ProxyConfig{
		Enable: true,
		Type:   "invalid-scheme",
		Host:   "127.0.0.1",
		Port:   7890,
	}
	cfgMu.Unlock()
	if err := p.Reload(context.Background()); err == nil {
		t.Fatal("Reload with invalid proxy config should return error")
	}

	// 3. 修正配置后再次重载应恢复正常
	cfgMu.Lock()
	currentCfg = validTestConfig()
	cfgMu.Unlock()
	if err := p.Reload(context.Background()); err != nil {
		t.Fatalf("Reload after fixing config failed: %v", err)
	}

	// 4. 取消 ctx 优雅停止
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Program.Run returned error on graceful stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Program.Run did not exit after cancel")
	}

	// 5. 停止后再调 Reload 应立即返回错误，不会阻塞
	if err := p.Reload(context.Background()); err == nil {
		t.Fatal("Reload after Program stopped should return error")
	}
}

func TestProgramStartStopAndCheckDownloader(t *testing.T) {
	db := newTestDB(t)

	p := NewProgram(db)
	p.loadConfig = validTestConfig

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx)
	}()

	// 初始启动后 Start 应幂等成功，且处于运行状态
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start when running failed: %v", err)
	}
	if !p.IsRunning() {
		t.Fatal("IsRunning() = false, want true")
	}
	if err := p.CheckDownloader(context.Background()); err != nil {
		t.Fatalf("CheckDownloader when running failed: %v", err)
	}

	// Stop 暂停后台实例但不退出 Run
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if p.IsRunning() {
		t.Fatal("IsRunning() = true after Stop, want false")
	}
	if err := p.CheckDownloader(context.Background()); err == nil {
		t.Fatal("CheckDownloader when stopped should return error")
	}
	// 再次 Stop 应幂等成功
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}

	// Start 恢复运行
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start after Stop failed: %v", err)
	}
	if !p.IsRunning() {
		t.Fatal("IsRunning() = false after Start, want true")
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Program.Run error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Program.Run did not exit")
	}
	if p.IsRunning() {
		t.Fatal("IsRunning() = true after Run exited, want false")
	}
}

type stubCheckDownloader struct {
	download.BaseDownloader
	checkFn func(ctx context.Context) error
}

func (s *stubCheckDownloader) Check(ctx context.Context) error {
	return s.checkFn(ctx)
}

func TestProgramStartupCheck_StopsOnAuthError(t *testing.T) {
	db := newTestDB(t)

	var checks atomic.Int32
	var authFailed atomic.Bool
	authFailed.Store(true)
	firstCheckDone := make(chan struct{}, 1)

	p := NewProgram(db)
	p.loadConfig = validTestConfig
	p.checkRetryInitial = 10 * time.Millisecond
	p.checkRetryMax = 20 * time.Millisecond
	p.initDownloader = func(cfg *conf.DownloaderConfig) (*download.DownloadClient, error) {
		mock := download.NewMockDownloader()
		_ = mock.Init(cfg)
		return &download.DownloadClient{
			SavePath: cfg.SavePath,
			Downloader: &stubCheckDownloader{
				BaseDownloader: mock,
				checkFn: func(context.Context) error {
					n := checks.Add(1)
					if n == 1 {
						select {
						case firstCheckDone <- struct{}{}:
						default:
						}
					}
					if authFailed.Load() {
						return apperrors.Mark(errors.New("[qBittorrent] API key 无效，请检查 token 配置"), apperrors.ErrConfig)
					}
					return nil
				},
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx)
	}()

	select {
	case <-firstCheckDone:
	case <-time.After(2 * time.Second):
		t.Fatal("initial Check was not called")
	}

	// 鉴权失败（ErrConfig，不可重试）不应自动重试，应停留在暂停态等待配置修复
	time.Sleep(60 * time.Millisecond)
	if got := checks.Load(); got != 1 {
		t.Fatalf("checks = %d, want 1 (should not retry on auth error)", got)
	}
	if p.IsRunning() {
		t.Fatal("IsRunning() = true after auth error, want false")
	}

	// 修正配置后重载应成功启动
	authFailed.Store(false)
	if err := p.Reload(context.Background()); err != nil {
		t.Fatalf("Reload after fixing auth failed: %v", err)
	}
	if !p.IsRunning() {
		t.Fatal("IsRunning() = false after Reload, want true")
	}

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Program.Run error: %v", err)
	}
}

func TestProgramStartupCheck_RetriesOnTransientError(t *testing.T) {
	db := newTestDB(t)

	var checks atomic.Int32
	p := NewProgram(db)
	p.loadConfig = validTestConfig
	p.checkRetryInitial = 10 * time.Millisecond
	p.checkRetryMax = 20 * time.Millisecond
	p.initDownloader = func(cfg *conf.DownloaderConfig) (*download.DownloadClient, error) {
		mock := download.NewMockDownloader()
		_ = mock.Init(cfg)
		return &download.DownloadClient{
			SavePath: cfg.SavePath,
			Downloader: &stubCheckDownloader{
				BaseDownloader: mock,
				checkFn: func(context.Context) error {
					if checks.Add(1) <= 2 {
						return apperrors.Mark(errors.New("connection refused"), apperrors.ErrTransient)
					}
					return nil
				},
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !p.IsRunning() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !p.IsRunning() {
		t.Fatalf("Program did not recover after network retries (checks=%d)", checks.Load())
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("checks = %d, want >= 3", got)
	}

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Program.Run error: %v", err)
	}
}

func TestProgramStartupCheck_NetworkRetryStopsOnStopCmd(t *testing.T) {
	db := newTestDB(t)

	var checks atomic.Int32
	firstAttempt := make(chan struct{}, 1)

	p := NewProgram(db)
	p.loadConfig = validTestConfig
	p.checkRetryInitial = 50 * time.Millisecond
	p.checkRetryMax = 100 * time.Millisecond
	p.initDownloader = func(cfg *conf.DownloaderConfig) (*download.DownloadClient, error) {
		mock := download.NewMockDownloader()
		_ = mock.Init(cfg)
		return &download.DownloadClient{
			SavePath: cfg.SavePath,
			Downloader: &stubCheckDownloader{
				BaseDownloader: mock,
				checkFn: func(context.Context) error {
					if checks.Add(1) == 1 {
						select {
						case firstAttempt <- struct{}{}:
						default:
						}
					}
					return apperrors.Mark(errors.New("dial tcp: connection refused"), apperrors.ErrTransient)
				},
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx)
	}()

	select {
	case <-firstAttempt:
	case <-time.After(2 * time.Second):
		t.Fatal("initial Check was not called")
	}

	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop during network retry failed: %v", err)
	}
	afterStop := checks.Load()
	time.Sleep(120 * time.Millisecond)
	if got := checks.Load(); got != afterStop {
		t.Fatalf("checks continued after Stop: before=%d after=%d", afterStop, got)
	}

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Program.Run error: %v", err)
	}
}
