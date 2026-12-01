package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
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

func validTestConfig() *model.Config {
	return &model.Config{
		Program: model.ProgramConfig{
			RssTime: 3600,
		},
		Downloader: model.DownloaderConfig{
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
	p.loadConfig = func() *model.Config {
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
	currentCfg.Proxy = model.ProxyConfig{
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
