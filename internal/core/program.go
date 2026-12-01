package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/logger"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/refresh"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/scheduler"
	"goto-bangumi/internal/task"
	"goto-bangumi/internal/taskrunner"
	"goto-bangumi/internal/taskrunner/handlers"
)

const defaultShutdownTimeout = 15 * time.Second

// Program 管理可热重载的后台运行代次（下载器、任务执行器、定时调度器）。
// 配置、日志、数据库与 HTTP 服务作为常驻资源由调用方统一管理生命周期。
type Program struct {
	db         *database.DB
	reloadCh   chan chan error
	stopped    chan struct{}
	loadConfig func() *model.Config
}

// runtime 表示基于某一版配置构建的单代后台实例。
type runtime struct {
	downloader *download.DownloadClient
	runner     *taskrunner.TaskRunner
	scheduler  *scheduler.Scheduler
}

// NewProgram 创建后台运行管理器，复用外部常驻的数据库连接。
func NewProgram(db *database.DB) *Program {
	return &Program{
		db:         db,
		reloadCh:   make(chan chan error),
		stopped:    make(chan struct{}),
		loadConfig: conf.Get,
	}
}

// Reload 触发后台热重载：先停止当前后台代次并释放旧连接，再用最新配置重建并启动新代次。
func (p *Program) Reload(ctx context.Context) error {
	reply := make(chan error, 1)
	select {
	case p.reloadCh <- reply:
	case <-p.stopped:
		return errors.New("[program] 程序已停止，无法重载")
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case err := <-reply:
		return err
	case <-p.stopped:
		return errors.New("[program] 程序已停止，重载中止")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run 阻塞管理后台运行代次的启动、热重载与优雅退出，直到 ctx 被取消且当前代次安全停止。
func (p *Program) Run(ctx context.Context) error {
	defer close(p.stopped)

	var pendingReply chan error
	sendReply := func(err error) {
		if pendingReply != nil {
			pendingReply <- err
			pendingReply = nil
		}
	}

	for {
		rt, err := p.buildRuntime(p.loadConfig())
		sendReply(err)
		if err != nil {
			// 配置加载或模块初始化失败时不退出进程，保留 WebUI 供用户修正配置后再次重载
			slog.Error("[program] 初始化后台运行实例失败，等待配置重载", "error", err)
			select {
			case <-ctx.Done():
				return nil
			case reply := <-p.reloadCh:
				pendingReply = reply
				continue
			}
		}

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- rt.run(runCtx)
		}()

		select {
		case <-ctx.Done():
			cancel()
			runErr := <-done
			closeErr := rt.close()
			slog.Info("程序已停止")
			return errors.Join(runErr, closeErr)
		case reply := <-p.reloadCh:
			slog.Info("[program] 收到热重载请求，正在停止旧后台实例...")
			cancel()
			if err := <-done; err != nil {
				slog.Error("[program] 停止旧后台实例超时或失败", "error", err)
			}
			if err := rt.close(); err != nil {
				slog.Error("[program] 释放旧后台资源失败", "error", err)
			}
			pendingReply = reply
		}
	}
}

// buildRuntime 根据当前配置初始化并组装新一代后台组件（需在旧代次完全停止后调用）。
func (p *Program) buildRuntime(cfg *model.Config) (*runtime, error) {
	if cfg == nil {
		return nil, errors.New("[program] 配置未初始化")
	}

	// 动态调整日志等级
	if cfg.Program.DebugEnable {
		logger.SetLevel(slog.LevelDebug)
	} else {
		logger.SetLevel(slog.LevelInfo)
	}

	// Initialize modules with injected config
	netClient, err := network.New(network.WithProxy(&cfg.Proxy))
	if err != nil {
		return nil, fmt.Errorf("[program] 初始化网络客户端失败: %w", err)
	}
	network.SetDefault(netClient)
	parser.Init(&cfg.Parser)
	notification.NotificationClient.Init(&cfg.Notification)
	rename.Init(&cfg.Rename)

	downloader := download.NewDownloadClient()
	if err := downloader.Init(&cfg.Downloader); err != nil {
		return nil, fmt.Errorf("[program] 初始化下载器失败: %w", err)
	}

	// 创建 taskrunner 并注册各阶段处理器
	renamer := rename.New(p.db, downloader)
	refresher := refresh.New(p.db)
	runner := taskrunner.New(8, 4)
	runner.Register(model.PhaseAdding, handlers.NewAddHandler(downloader))                         // 添加到下载器（持有下载槽位）
	runner.RegisterBatch(model.PhaseDownloading, handlers.NewDownloadingHandler(p.db, downloader)) // 批量检查入列与下载进度
	runner.Register(model.PhaseRenaming, handlers.NewRenameHandler(p.db, renamer))                   // 重命名文件

	// 创建调度器并注册定时任务
	sched := scheduler.New()
	sched.AddTask(task.NewRSSRefreshTask(cfg.Program, runner, p.db, refresher))

	return &runtime{
		downloader: downloader,
		runner:     runner,
		scheduler:  sched,
	}, nil
}

// run 启动单代后台协程并等待其安全退出（超时返回错误）。
func (rt *runtime) run(ctx context.Context) error {
	var wg sync.WaitGroup

	// 启动时检查一次下载器, 失败只记录日志
	wg.Go(func() {
		if err := rt.downloader.CheckConnection(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("[program] 下载器检查失败", "error", err)
		}
	})

	// 运行任务执行器与定时调度器
	wg.Go(func() {
		rt.runner.Run(ctx)
	})
	wg.Go(func() {
		rt.scheduler.Run(ctx)
	})

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}

	timer := time.NewTimer(defaultShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
		slog.Info("[program] 所有后台任务已安全停止")
		return nil
	case <-timer.C:
		return fmt.Errorf("[program] 优雅停止超时（%s）", defaultShutdownTimeout)
	}
}

// close 释放单代后台持有的连接资源（不关闭外部常驻的 db 与 logger）。
func (rt *runtime) close() error {
	if rt.downloader != nil {
		if err := rt.downloader.Close(); err != nil {
			return fmt.Errorf("close downloader: %w", err)
		}
	}
	return nil
}

// TODO: 当前热重载采用整代重建后台实例的方式，后续如需要更细粒度地仅重载变更模块再拆分
