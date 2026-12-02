package taskrunner

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"goto-bangumi/internal/model"
)

/*
整体的一个思路说明
一个任务有几个阶段，每个阶段有对应的单任务 handler 或批量 batchHandler
所有和下载器有关的交互都要提交任务来运行，不允许自己跑
下载任务同时最多持有 maxDownload 个下载槽位，槽位有超时机制，超过时间会被强制释放，让其他任务有机会下载
批量阶段（如 PhaseDownloading）不走单任务信号量，由独立 batcher 协程按防抖周期集中拉取一次列表并统一结算
每个任务以种子 Link 去重、可被单独取消；遇到不可重试错误立即终止不再处理

Task 并发模型（一任务一协程 + 信号量租约 + 独立 Batcher）
1. 每个通过 Submit 提交的任务拥有自己独立的 goroutine，用协程调用栈串行推进各个阶段，
   不再维护中心 scheduler、显式 TaskState 或任务级锁。
2. 并发与资源限制通过两个有缓冲 channel 信号量控制，且获取顺序严格单向（downloadSem -> workSem），无死锁：
   - downloadSem（容量 maxDownload）：跨 PhaseAdding / PhaseDownloading 持有，经 slotLease 管理，
     离开下载阶段、失败、取消或超过 slotTimeout 时自动释放（sync.Once 保证只释放一次）。
   - workSem（容量 maxConcurrency）：仅在执行单任务 handler 期间占用；PollAfter 休眠与批量阶段不占用。
3. 批量阶段由对应的 phaseBatcher 单协程独占成员集合与定时器（零锁）；任务进入批量阶段后将读写权交给
   batchLoop，阻塞等待该阶段结算完成或自身 ctx 取消。
4. TaskRunner 仅用一把 r.mu 保护 active 去重表与 closed 状态（临界区极短且不嵌套其他锁）。
   Cancel 会立即移除 active 占位并取消旧任务 ctx，允许同 Link 的新任务立刻重新 Submit；
   旧任务退出时按 entry 指针身份清理 active，绝不误删新任务。
5. 所有任务 ctx 与 batcher 均直接从 Start(ctx) 传入的父 ctx（如 Program 单代 runtime 的 runCtx）派生；
   父 ctx 取消时自动级联中止所有在途任务、等待休眠与批量轮询循环，调用 Wait() 标记 closed 并等待全部协程安全退出。
*/

type taskEntry struct {
	task   *model.Task
	cancel context.CancelFunc
}

// TaskRunner 任务执行器
type TaskRunner struct {
	handlers      map[model.TaskPhase]PhaseFunc
	batchers      map[model.TaskPhase]*phaseBatcher
	batchDebounce time.Duration
	slotTimeout   time.Duration

	// 信号量：len = 当前占用数，cap = 上限
	workSem     chan struct{}
	downloadSem chan struct{}

	// 保护 runCtx、active 与 closed，临界区极短且不嵌套其他锁
	mu     sync.Mutex
	runCtx context.Context
	active map[string]*taskEntry
	closed bool

	wg sync.WaitGroup
}

// New 创建任务执行器（纯初始化，需调用 Start(ctx) 绑定父上下文后才接受任务）。
// maxConcurrency 表示单任务 handler 的最大并行数；
// maxDownload 表示最多同时持有下载流水线槽位的任务数（槽位跨 Adding/Downloading 阶段持有）。
// 默认调用配置通常为并行任务数 8，下载槽位数 4。
func New(maxConcurrency, maxDownload int) *TaskRunner {
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	if maxDownload <= 0 {
		maxDownload = 1
	}
	return &TaskRunner{
		handlers:      make(map[model.TaskPhase]PhaseFunc),
		batchers:      make(map[model.TaskPhase]*phaseBatcher),
		batchDebounce: 2 * time.Second,
		slotTimeout:   10 * time.Minute,
		workSem:       make(chan struct{}, maxConcurrency),
		downloadSem:   make(chan struct{}, maxDownload),
		active:        make(map[string]*taskEntry),
	}
}

// Register 注册单任务阶段处理器（应在 Start 启动前调用）
func (r *TaskRunner) Register(phase model.TaskPhase, handler PhaseFunc) {
	r.handlers[phase] = handler
}

// RegisterBatch 注册批量阶段处理器（同一阶段所有任务由单协程集中拉取并结算，应在 Start 启动前调用）
func (r *TaskRunner) RegisterBatch(phase model.TaskPhase, handler BatchPhaseFunc) {
	r.batchers[phase] = newPhaseBatcher(phase, handler)
}

// Start 绑定父上下文并同步启动全部批量阶段轮询循环，返回时执行器已就绪可接收 Submit。
// 若 ctx 已取消、执行器已关闭或已启动，则安全忽略。
func (r *TaskRunner) Start(ctx context.Context) {
	r.mu.Lock()
	if r.closed || r.runCtx != nil {
		r.mu.Unlock()
		return
	}
	if ctx.Err() != nil {
		r.closed = true
		r.mu.Unlock()
		return
	}
	r.runCtx = ctx
	debounce := r.batchDebounce
	for _, b := range r.batchers {
		r.wg.Go(func() {
			b.run(ctx, debounce)
		})
	}
	r.mu.Unlock()

	slog.Info("[taskrunner] 任务执行器已启动")
}

// Wait 标记执行器关闭拒绝新任务，并阻塞等待全部在途任务与批量轮询协程退出。
// 调用方应在取消 Start(ctx) 传入的父 ctx 后调用 Wait()。
func (r *TaskRunner) Wait() {
	// 先在 r.mu 下设置 closed=true，与 Submit 内的 wg.Go 形成严格顺序，消除 wg.Add/Wait 竞态。
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()

	r.wg.Wait()
	slog.Info("[taskrunner] 任务执行器已停止")
}

// Submit 提交任务。按 task.Torrent.Link 去重；若执行器未启动、已关闭、父 ctx 已取消或同 link 任务已在途，返回 false。
func (r *TaskRunner) Submit(task *model.Task) bool {
	link := task.Torrent.Link

	r.mu.Lock()
	if r.closed || r.runCtx == nil || r.runCtx.Err() != nil {
		r.mu.Unlock()
		slog.Debug("[taskrunner] 执行器未运行，忽略新任务", "link", link)
		return false
	}
	if _, exists := r.active[link]; exists {
		r.mu.Unlock()
		slog.Debug("[taskrunner] 任务已存在，忽略", "link", link)
		return false
	}

	taskCtx, cancel := context.WithCancel(r.runCtx)
	task.Ctx = taskCtx
	entry := &taskEntry{
		task:   task,
		cancel: cancel,
	}
	r.active[link] = entry
	// 在锁内调用 wg.Go，配合 Wait 在锁内设置 closed=true 后再 wg.Wait()，保证无 Add/Wait 竞态。
	r.wg.Go(func() {
		r.runTask(taskCtx, link, entry)
	})
	r.mu.Unlock()

	slog.Debug("[taskrunner] 提交任务", "torrent", task.Torrent.Name)
	return true
}

// Cancel 取消指定 link 的在途任务，立即释放去重占位并触发其上下文取消。
func (r *TaskRunner) Cancel(link string) {
	r.mu.Lock()
	entry, ok := r.active[link]
	if !ok {
		r.mu.Unlock()
		slog.Debug("[taskrunner] 取消任务失败，任务不存在", "link", link)
		return
	}
	delete(r.active, link)
	r.mu.Unlock()

	entry.cancel()
}

func (r *TaskRunner) unregister(link string, entry *taskEntry) {
	entry.cancel()
	r.mu.Lock()
	if r.active[link] == entry {
		delete(r.active, link)
	}
	r.mu.Unlock()
}

// runTask 单个任务的完整生命周期协程。
func (r *TaskRunner) runTask(ctx context.Context, link string, entry *taskEntry) {
	defer r.unregister(link, entry)

	task := entry.task
	var lease *slotLease
	defer func() {
		lease.Release()
	}()

	for !task.CurrentPhase.IsTerminal() {
		if ctx.Err() != nil {
			return
		}

		// 1. 下载槽位管理：进入下载阶段时申请；离开下载阶段后立即释放。
		// 若租约因 slotTimeout 已提前自动归还，lease 指针仍非 nil，不会重复抢占新槽位。
		if needsDownloadSlot(task.CurrentPhase) && lease == nil {
			var ok bool
			lease, ok = r.acquireDownloadSlot(ctx, task.Torrent.Name)
			if !ok {
				return
			}
		} else if !needsDownloadSlot(task.CurrentPhase) && lease != nil {
			lease.Release()
			lease = nil
		}

		if task.StartTime.IsZero() {
			task.StartTime = time.Now()
		}

		// 2. 批量阶段：移交 phaseBatcher 统一轮询，阻塞直到结算完成或任务取消
		if b, ok := r.batchers[task.CurrentPhase]; ok {
			res, ok := b.wait(ctx, task)
			if !ok {
				return
			}
			if !r.settle(ctx, task, res) {
				return
			}
			continue
		}

		// 3. 单任务阶段：未注册 handler 时直接推进到下一阶段
		handler := r.handlers[task.CurrentPhase]
		if handler == nil {
			if !advancePhase(task) {
				return
			}
			continue
		}

		res := r.execSingle(ctx, task, handler)
		if res.Err == nil && res.PollAfter > 0 {
			if !sleepCtx(ctx, res.PollAfter) {
				return
			}
			continue
		}
		if !r.settle(ctx, task, res) {
			return
		}
	}
}

// execSingle 在 workSem 并发限制下执行一次单任务阶段处理器。
func (r *TaskRunner) execSingle(ctx context.Context, task *model.Task, handler PhaseFunc) PhaseResult {
	select {
	case r.workSem <- struct{}{}:
	case <-ctx.Done():
		return PhaseResult{Err: ctx.Err()}
	}
	defer func() { <-r.workSem }()

	return handler(ctx, task)
}

// settle 结算一次阶段执行结果，返回 true 表示任务继续推进，false 表示任务已终止。
func (r *TaskRunner) settle(ctx context.Context, task *model.Task, res PhaseResult) bool {
	if ctx.Err() != nil || errors.Is(res.Err, context.Canceled) {
		slog.Debug("[taskrunner] 任务已取消",
			"torrent", task.Torrent.Name,
			"phase", task.CurrentPhase)
		return false
	}
	if res.Err != nil {
		slog.Error("[taskrunner] 任务失败",
			"torrent", task.Torrent.Name,
			"phase", task.CurrentPhase,
			"error", res.Err)
		task.CurrentPhase = model.PhaseFailed
		task.ErrorMsg = res.Err.Error()
		return false
	}
	return advancePhase(task)
}

// advancePhase 推进任务到下一阶段，返回 true 表示尚未到达终态。
func advancePhase(task *model.Task) bool {
	oldPhase := task.CurrentPhase
	nextPhase := oldPhase + 1
	// PhaseCompleted / PhaseFailed 统一推进到 PhaseEnd
	if oldPhase >= model.PhaseCompleted {
		nextPhase = model.PhaseEnd
	}
	task.CurrentPhase = nextPhase
	task.RetryCount = 0

	if nextPhase == model.PhaseEnd {
		slog.Debug("[taskrunner] 任务完成", "torrent", task.Torrent.Name)
		return false
	}

	slog.Debug("[taskrunner] 阶段变更",
		"torrent", task.Torrent.Name,
		"from", oldPhase,
		"to", nextPhase)
	return true
}

// sleepCtx 可被 ctx 中断的等待休眠，正常到期返回 true，被取消返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// needsDownloadSlot 判断阶段是否需要持有下载槽位
func needsDownloadSlot(phase model.TaskPhase) bool {
	return phase <= model.PhaseDownloading
}
