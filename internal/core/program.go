package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/logger"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/pipeline"
	"goto-bangumi/internal/refresh"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/rss"
	"goto-bangumi/internal/scheduler"
	"goto-bangumi/internal/task"
)

const (
	defaultShutdownTimeout   = 15 * time.Second
	defaultCheckRetryInitial = 5 * time.Second
	defaultCheckRetryMax     = 30 * time.Second
)

type cmdKind int

const (
	cmdStart cmdKind = iota
	cmdStop
	cmdReload
)

type programCmd struct {
	kind  cmdKind
	reply chan error
}

// Program 管理可热重载的后台运行代次（下载器、任务执行器、定时调度器）。
// 配置、日志、数据库与 HTTP 服务作为常驻资源由调用方统一管理生命周期。
type Program struct {
	db                *database.DB
	cmdCh             chan programCmd
	stopped           chan struct{}
	running           atomic.Bool
	rtMu              sync.RWMutex
	active            *runtime
	loadConfig        func() *conf.Config
	initDownloader    func(*conf.DownloaderConfig) (*download.DownloadClient, error)
	checkRetryInitial time.Duration
	checkRetryMax     time.Duration
}

// runtime 表示基于某一版配置构建的单代后台实例。
type runtime struct {
	downloader *download.DownloadClient
	pipeline   *pipeline.Pipeline
	refresher  *refresh.Refresher
	scheduler  *scheduler.Scheduler
}

// NewProgram 创建后台运行管理器，复用外部常驻的数据库连接。
func NewProgram(db *database.DB) *Program {
	return &Program{
		db:                db,
		cmdCh:             make(chan programCmd),
		stopped:           make(chan struct{}),
		loadConfig:        conf.Get,
		initDownloader:    defaultInitDownloader,
		checkRetryInitial: defaultCheckRetryInitial,
		checkRetryMax:     defaultCheckRetryMax,
	}
}

func defaultInitDownloader(cfg *conf.DownloaderConfig) (*download.DownloadClient, error) {
	dl := download.NewDownloadClient()
	if err := dl.Init(cfg); err != nil {
		return nil, err
	}
	return dl, nil
}

// IsRunning 返回后台运行实例当前是否处于运行状态。
func (p *Program) IsRunning() bool {
	return p.running.Load()
}

// Start 启动或恢复后台运行实例；若已在运行则直接返回 nil。
func (p *Program) Start(ctx context.Context) error {
	return p.sendCmd(ctx, cmdStart)
}

// Stop 暂停并释放当前后台运行实例（不退出主进程，保持 WebUI 可用）。
func (p *Program) Stop(ctx context.Context) error {
	return p.sendCmd(ctx, cmdStop)
}

// Reload 触发后台热重载：先停止当前后台代次并释放旧连接，再用最新配置重建并启动新代次。
func (p *Program) Reload(ctx context.Context) error {
	return p.sendCmd(ctx, cmdReload)
}

func (p *Program) sendCmd(ctx context.Context, kind cmdKind) error {
	reply := make(chan error, 1)
	select {
	case p.cmdCh <- programCmd{kind: kind, reply: reply}:
	case <-p.stopped:
		return errors.New("[program] 程序已停止，无法执行操作")
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case err := <-reply:
		return err
	case <-p.stopped:
		return errors.New("[program] 程序已停止，操作中止")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Program) currentRuntime() *runtime {
	p.rtMu.RLock()
	defer p.rtMu.RUnlock()
	return p.active
}

func (p *Program) setActiveRuntime(rt *runtime) {
	p.rtMu.Lock()
	p.active = rt
	p.rtMu.Unlock()
	p.running.Store(rt != nil)
}

// CheckDownloader 检查当前运行代次的下载器连通性。
func (p *Program) CheckDownloader(ctx context.Context) error {
	rt := p.currentRuntime()
	if rt == nil || rt.downloader == nil {
		return errors.New("[program] 下载器未初始化或后台服务未运行")
	}
	return rt.downloader.CheckConnection(ctx)
}

// RefreshAllRSS 立即使用当前运行代次刷新所有启用的 RSS 订阅。
func (p *Program) RefreshAllRSS(ctx context.Context) error {
	rt := p.currentRuntime()
	if rt == nil || rt.refresher == nil || rt.pipeline == nil {
		return errors.New("[program] 后台服务未运行，无法刷新 RSS")
	}
	rssList, err := p.db.RSS.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("[program] 获取活跃 RSS 列表失败: %w", err)
	}
	for _, item := range rssList {
		if err := ctx.Err(); err != nil {
			return err
		}
		rt.refresher.RefreshFeed(ctx, item, rt.pipeline)
	}
	return nil
}

// RefreshRSS 立即使用当前运行代次刷新单个 RSS 订阅。
func (p *Program) RefreshRSS(ctx context.Context, item *model.RSSItem) error {
	if item == nil {
		return errors.New("[program] RSS 项为空")
	}
	rt := p.currentRuntime()
	if rt == nil || rt.refresher == nil || rt.pipeline == nil {
		return errors.New("[program] 后台服务未运行，无法刷新 RSS")
	}
	rt.refresher.RefreshFeed(ctx, item, rt.pipeline)
	return nil
}

// DeleteDownloads 调用当前运行代次的下载器删除指定 hash 列表对应的任务/文件。
func (p *Program) DeleteDownloads(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	rt := p.currentRuntime()
	if rt == nil || rt.downloader == nil {
		return errors.New("[program] 下载器未初始化或后台服务未运行")
	}
	return rt.downloader.Delete(ctx, hashes)
}

// SubmitDownload 向当前运行代次的种子流水线提交单个种子下载（新建或重置失败/禁用状态后入队）。
func (p *Program) SubmitDownload(ctx context.Context, torrent *model.Torrent, bangumi *model.Bangumi) error {
	if torrent == nil {
		return errors.New("[program] 种子为空")
	}
	rt := p.currentRuntime()
	if rt == nil || rt.pipeline == nil {
		return errors.New("[program] 后台服务未运行，无法提交下载任务")
	}
	if bangumi != nil {
		torrent.Bangumi = bangumi
		if torrent.BangumiID == 0 {
			torrent.BangumiID = bangumi.ID
		}
	}
	return rt.pipeline.SubmitManual(ctx, torrent)
}

// RetryTorrent 按失败阶段精准重试指定的失败种子。
func (p *Program) RetryTorrent(ctx context.Context, link string) error {
	rt := p.currentRuntime()
	if rt == nil || rt.pipeline == nil {
		return errors.New("[program] 后台服务未运行，无法重试任务")
	}
	return rt.pipeline.Retry(ctx, link)
}

// CancelTorrent 取消指定种子在当前运行代次中的在途任务（若后台未运行则安全忽略）。
func (p *Program) CancelTorrent(ctx context.Context, link string) {
	rt := p.currentRuntime()
	if rt == nil || rt.pipeline == nil {
		return
	}
	rt.pipeline.Cancel(ctx, link)
}

// CancelBangumiTorrents 取消指定番剧关联的所有在途种子任务（若后台未运行则安全忽略）。
func (p *Program) CancelBangumiTorrents(ctx context.Context, ids []uint) {
	rt := p.currentRuntime()
	if rt == nil || rt.pipeline == nil {
		return
	}
	rt.pipeline.CancelByBangumiIDs(ctx, ids)
}

// Run 阻塞管理后台运行代次的启动、暂停、热重载与优雅退出，直到 ctx 被取消且当前代次安全停止。
func (p *Program) Run(ctx context.Context) error {
	defer func() {
		p.setActiveRuntime(nil)
		close(p.stopped)
	}()

	var pendingReply chan error
	sendReply := func(err error) {
		if pendingReply != nil {
			pendingReply <- err
			pendingReply = nil
		}
	}

	shouldRun := true
	for {
		if !shouldRun {
			select {
			case <-ctx.Done():
				return nil
			case cmd := <-p.cmdCh:
				switch cmd.kind {
				case cmdStop:
					cmd.reply <- nil
				case cmdStart, cmdReload:
					pendingReply = cmd.reply
					shouldRun = true
				}
			}
			continue
		}

		rt, err := p.buildRuntime(p.loadConfig())
		if err != nil {
			sendReply(err)
			// 配置加载或模块初始化失败时不退出进程，保留 WebUI 供用户修正配置后再次重载
			slog.Error("[program] 初始化后台运行实例失败，等待配置重载", "error", err)
			shouldRun = false
			continue
		}

		// 启动后台任务前先强制检查下载器：
		// - 鉴权/配置错误立即停止重试并停留在暂停态，保留 WebUI 供用户修正配置
		// - 暂时性错误（网络不可达等）自动退避重试，期间仍响应 Stop / Reload / 进程退出
		ready, nextRun, nextPending, exited := p.waitDownloaderReady(ctx, rt, &pendingReply)
		if exited {
			slog.Info("程序已停止")
			return nil
		}
		if !ready {
			shouldRun = nextRun
			if nextPending != nil {
				pendingReply = nextPending
			}
			continue
		}

		runCtx, cancel := context.WithCancel(ctx)
		// 先同步启动种子流水线（绑定 runCtx 并从数据库恢复未完成任务），确保对外开放 API 与定时调度器时流水线已就绪
		rt.pipeline.Start(runCtx)
		p.setActiveRuntime(rt)

		done := make(chan error, 1)
		go func() {
			done <- rt.run(runCtx)
		}()
		sendReply(nil)

		stopCurrent := func() error {
			p.setActiveRuntime(nil)
			cancel()
			runErr := <-done
			closeErr := rt.close()
			return errors.Join(runErr, closeErr)
		}

		// 运行态事件循环：处理 Start（幂等）/ Stop（暂停）/ Reload（重建）/ 进程退出
		for {
			select {
			case <-ctx.Done():
				stopErr := stopCurrent()
				slog.Info("程序已停止")
				return stopErr
			case cmd := <-p.cmdCh:
				switch cmd.kind {
				case cmdStart:
					cmd.reply <- nil
				case cmdStop:
					slog.Info("[program] 收到暂停请求，正在停止后台实例...")
					stopErr := stopCurrent()
					if stopErr != nil {
						slog.Error("[program] 暂停后台实例失败", "error", stopErr)
					}
					cmd.reply <- stopErr
					shouldRun = false
					goto nextCycle
				case cmdReload:
					slog.Info("[program] 收到热重载请求，正在停止旧后台实例...")
					if stopErr := stopCurrent(); stopErr != nil {
						slog.Error("[program] 停止或释放旧后台实例失败", "error", stopErr)
					}
					pendingReply = cmd.reply
					shouldRun = true
					goto nextCycle
				}
			}
		}
	nextCycle:
	}
}

// waitDownloaderReady 在后台实例正式激活前执行下载器连通性检查：
// 仅在检查通过后返回 ready=true；遇到不可重试错误（如 API key 无效、路径异常）直接放弃；
// 遇到暂时性错误（apperrors.IsRetryable）按指数退避自动重试，并在检查与等待期间持续响应 Stop / Reload / 退出信号。
func (p *Program) waitDownloaderReady(
	ctx context.Context,
	rt *runtime,
	pendingReply *chan error,
) (ready bool, shouldRun bool, nextPending chan error, exited bool) {
	replyPending := func(err error) {
		if *pendingReply != nil {
			*pendingReply <- err
			*pendingReply = nil
		}
	}
	closeRT := func() {
		if err := rt.close(); err != nil {
			slog.Error("[program] 释放待启动后台实例失败", "error", err)
		}
	}

	initialDelay := p.checkRetryInitial
	if initialDelay <= 0 {
		initialDelay = defaultCheckRetryInitial
	}
	maxDelay := p.checkRetryMax
	if maxDelay <= 0 {
		maxDelay = defaultCheckRetryMax
	}
	retryDelay := initialDelay

	for {
		checkCtx, checkCancel := context.WithCancel(ctx)
		checkDone := make(chan error, 1)
		go func() {
			checkDone <- rt.downloader.CheckConnection(checkCtx)
		}()

		var checkErr error
		select {
		case checkErr = <-checkDone:
			checkCancel()
		case <-ctx.Done():
			checkCancel()
			<-checkDone
			replyPending(ctx.Err())
			closeRT()
			return false, false, nil, true
		case cmd := <-p.cmdCh:
			checkCancel()
			<-checkDone
			closeRT()
			switch cmd.kind {
			case cmdStop:
				replyPending(errors.New("[program] 启动被暂停指令中止"))
				cmd.reply <- nil
				return false, false, nil, false
			case cmdReload:
				replyPending(errors.New("[program] 启动被重载指令中止"))
				return false, true, cmd.reply, false
			default: // cmdStart
				replyPending(errors.New("[program] 启动被新的启动指令替代"))
				return false, true, cmd.reply, false
			}
		}

		if checkErr == nil {
			return true, true, nil, false
		}

		if !apperrors.IsRetryable(checkErr) {
			// API key 无效、SavePath 非法等不可重试错误直接停止，保留 WebUI 供用户修正配置后重载
			slog.Error("[program] 下载器检查失败，停止自动重试", "error", checkErr)
			replyPending(checkErr)
			closeRT()
			return false, false, nil, false
		}

		// 暂时性错误（ErrTransient）：自动退避重试；若本次由手动 Start/Reload 触发，先回复错误避免接口长时间阻塞
		slog.Warn("[program] 下载器网络不可达，稍后自动重试", "retryIn", retryDelay, "error", checkErr)
		replyPending(checkErr)

		timer := time.NewTimer(retryDelay)
		select {
		case <-timer.C:
			retryDelay = min(retryDelay*2, maxDelay)
		case <-ctx.Done():
			timer.Stop()
			closeRT()
			return false, false, nil, true
		case cmd := <-p.cmdCh:
			timer.Stop()
			switch cmd.kind {
			case cmdStop:
				closeRT()
				cmd.reply <- nil
				return false, false, nil, false
			case cmdReload:
				closeRT()
				return false, true, cmd.reply, false
			case cmdStart:
				// 等待网络重试期间收到 Start，立即重置退避并立刻再查一次
				*pendingReply = cmd.reply
				retryDelay = initialDelay
			}
		}
	}
}

// buildRuntime 根据当前配置初始化并组装新一代后台组件（需在旧代次完全停止后调用）。
func (p *Program) buildRuntime(cfg *conf.Config) (*runtime, error) {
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
	bangumiParser := parser.New(netClient, &cfg.Parser)
	parser.SetDefault(bangumiParser)
	parser.InitTitleRules()
	notification.NotificationClient.Init(&cfg.Notification)
	rename.Init(&cfg.Rename)

	initDL := p.initDownloader
	if initDL == nil {
		initDL = defaultInitDownloader
	}
	downloader, err := initDL(&cfg.Downloader)
	if err != nil {
		return nil, fmt.Errorf("[program] 初始化下载器失败: %w", err)
	}

	// 创建种子流水线（数据库状态为单一事实来源，自动管理推下载、批量下载监控与重命名通知）
	rssClient := rss.NewClient(netClient)
	renamer := rename.New(p.db, downloader)
	refresher := refresh.New(p.db, bangumiParser, rssClient)
	pipe := pipeline.New(p.db, downloader, renamer, pipeline.DefaultOptions(cfg.Rename.Enable))

	// 创建调度器并注册定时任务
	sched := scheduler.New()
	sched.AddTask(task.NewRSSRefreshTask(cfg.Program, pipe, p.db, refresher))

	return &runtime{
		downloader: downloader,
		pipeline:   pipe,
		refresher:  refresher,
		scheduler:  sched,
	}, nil
}

// run 启动定时调度器并等待其与已启动的种子流水线全部安全退出（超时返回错误）。
// 调用前已由 Program.Run 完成下载器连通性检查并同步启动 Pipeline。
func (rt *runtime) run(ctx context.Context) error {
	var wg sync.WaitGroup

	// 定时调度器在流水线就绪后启动；ctx 取消后同步等待调度器与流水线全部协程安全退出
	wg.Go(func() {
		rt.scheduler.Run(ctx)
	})
	wg.Go(func() {
		<-ctx.Done()
		rt.pipeline.Wait()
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
