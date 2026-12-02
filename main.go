package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"golang.org/x/sync/errgroup"

	"goto-bangumi/internal/api"
	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/core"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/logger"
	"goto-bangumi/internal/network"
)

//go:embed all:webui/dist
var webuiFS embed.FS

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "program exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// logDir 和 dbDir 为同一目录
	logDir := "./data"
	posterDir := filepath.Join(logDir, "posters")
	// 创建数据与海报目录（如果不存在）
	if err := os.MkdirAll(posterDir, 0o755); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}

	// 初始化常驻层：配置 -> 日志 -> 数据库（defer 按逆序在所有服务退出后释放资源）
	if err := conf.Init(); err != nil {
		return fmt.Errorf("[main] 加载配置文件失败: %w", err)
	}
	cfg := conf.Get()

	logger.Init()
	defer logger.Close()
	if cfg.Program.DebugEnable {
		logger.SetLevel(slog.LevelDebug)
	}

	db, err := database.NewDB(nil)
	if err != nil {
		return fmt.Errorf("[main] 初始化数据库失败: %w", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			slog.Error("[main] 关闭数据库失败", "error", err)
		}
	}()
	defer network.Default().Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	// 提取内嵌的前端构建产物目录（设置了 GB_DEBUG 环境变量时跳过加载前端）
	distFS, err := loadWebUIFS()
	if err != nil {
		return err
	}

	// 收到首次退出信号后恢复默认信号处理，支持再次按 Ctrl+C 强制退出
	go func() {
		<-ctx.Done()
		slog.Info("收到退出信号，正在停止（再次按 Ctrl+C 强制退出）...")
		stop()
	}()

	// 启动可热重载的后台任务与常驻 API/WebUI 服务器，任一退出报错会自动取消另一方并等待全部收尾
	program := core.NewProgram(db)
	server := api.NewServer(cfg.Program.WebuiPort, distFS,
		api.WithDB(db),
		api.WithProgram(program),
		api.WithShutdown(cancelRun),
	)
	g, gctx := errgroup.WithContext(runCtx)
	g.Go(func() error {
		return program.Run(gctx)
	})
	g.Go(func() error {
		return server.Run(gctx)
	})
	return g.Wait()
}

// loadWebUIFS 返回内嵌前端静态文件目录；设置了 GB_DEBUG 环境变量时跳过加载并返回 nil。
func loadWebUIFS() (fs.FS, error) {
	if os.Getenv("GB_DEBUG") != "" {
		slog.Info("[main] 检测到 GB_DEBUG 环境变量，跳过加载内嵌前端")
		return nil, nil
	}
	distFS, err := fs.Sub(webuiFS, "webui/dist")
	if err != nil {
		return nil, fmt.Errorf("[main] 加载前端静态资源失败: %w", err)
	}
	return distFS, nil
}
