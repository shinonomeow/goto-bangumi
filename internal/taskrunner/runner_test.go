package taskrunner

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"goto-bangumi/internal/model"
)

func TestSubmitDeduplicatesAndAllowsResubmitAfterFinish(t *testing.T) {
	runner := New(2, 2)
	started := make(chan struct{})
	release := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return PhaseResult{}
	})
	startRunner(t, runner)

	t1 := model.NewAddTask(&model.Torrent{Link: "dup-link", Name: "dup"}, model.NewBangumi())
	if !runner.Submit(t1) {
		t.Fatal("first Submit should succeed")
	}
	if runner.Submit(model.NewAddTask(&model.Torrent{Link: "dup-link", Name: "dup-2"}, model.NewBangumi())) {
		t.Fatal("duplicate Submit while active should return false")
	}

	<-started
	close(release)
	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})

	t2 := model.NewAddTask(&model.Torrent{Link: "dup-link", Name: "dup-again"}, model.NewBangumi())
	if !runner.Submit(t2) {
		t.Fatal("Submit after previous task completed should succeed")
	}
	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0
	})
}

func TestMaxConcurrencyLimitsSingleHandlers(t *testing.T) {
	const maxConcurrency = 2
	runner := New(maxConcurrency, 4)

	var inFlight atomic.Int32
	var maxObserved atomic.Int32
	var completed atomic.Int32

	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		cur := inFlight.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)
		completed.Add(1)
		return PhaseResult{}
	})
	startRunner(t, runner)

	const total = 6
	for i := range total {
		runner.Submit(model.NewRenameTask(
			&model.Torrent{Link: fmt.Sprintf("rename-%d", i), Name: fmt.Sprintf("rename %d", i)},
			model.NewBangumi(),
		))
	}

	waitUntil(t, 2*time.Second, func() bool {
		return completed.Load() == total && activeCount(runner) == 0
	})

	if got := maxObserved.Load(); got > maxConcurrency {
		t.Fatalf("maxObserved concurrency = %d, want <= %d", got, maxConcurrency)
	}
	if got := maxObserved.Load(); got < maxConcurrency {
		t.Fatalf("maxObserved concurrency = %d, expected parallel execution up to %d", got, maxConcurrency)
	}
}

func TestDownloadSlotsLimitAndReleaseOnNextPhase(t *testing.T) {
	runner := New(4, 2)
	runner.batchDebounce = 10 * time.Millisecond

	var added atomic.Int32
	var renamed atomic.Int32
	allowFinish := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		added.Add(1)
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		results := make(map[*model.Task]PhaseResult, len(tasks))
		select {
		case <-allowFinish:
			for _, tk := range tasks {
				results[tk] = PhaseResult{}
			}
		default:
			for _, tk := range tasks {
				results[tk] = PhaseResult{PollAfter: 15 * time.Millisecond}
			}
		}
		return results
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		renamed.Add(1)
		return PhaseResult{}
	})
	startRunner(t, runner)

	// 提交 3 个下载任务，但下载槽位只有 2 个
	for i := range 3 {
		runner.Submit(model.NewAddTask(
			&model.Torrent{Link: fmt.Sprintf("dl-%d", i), Name: fmt.Sprintf("dl %d", i)},
			model.NewBangumi(),
		))
	}

	waitUntil(t, time.Second, func() bool {
		return added.Load() == 2
	})
	time.Sleep(40 * time.Millisecond)
	if got := added.Load(); got != 2 {
		t.Fatalf("added while download slots full = %d, want 2", got)
	}

	// 普通重命名任务不需要下载槽位，仍应正常完成
	runner.Submit(model.NewRenameTask(
		&model.Torrent{Link: "direct-rename", Name: "direct-rename"},
		model.NewBangumi(),
	))
	waitUntil(t, time.Second, func() bool {
		return renamed.Load() == 1
	})

	// 放行批量下载完成后，第 3 个下载任务应拿到释放出的槽位并最终全部完成
	close(allowFinish)
	waitUntil(t, 2*time.Second, func() bool {
		return added.Load() == 3 && renamed.Load() == 4 && activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})
}

func TestPollAfterRetriesPreserveRetryCountAndResetOnAdvance(t *testing.T) {
	runner := New(2, 2)

	var retrySeenInRename atomic.Int32
	done := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		task.RetryCount++
		if task.RetryCount < 3 {
			return PhaseResult{PollAfter: 15 * time.Millisecond}
		}
		return PhaseResult{}
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		retrySeenInRename.Store(int32(task.RetryCount))
		close(done)
		return PhaseResult{}
	})
	startRunner(t, runner)

	task := model.NewAddTask(&model.Torrent{Link: "retry-link", Name: "retry"}, model.NewBangumi())
	runner.Submit(task)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not reach PhaseRenaming after PollAfter retries")
	}

	if got := retrySeenInRename.Load(); got != 0 {
		t.Fatalf("RetryCount in next phase = %d, want 0", got)
	}
	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0
	})
}

func TestSingleHandlerErrTerminatesImmediately(t *testing.T) {
	runner := New(2, 2)
	var renameCalled atomic.Bool

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		return PhaseResult{Err: errors.New("auth failed")}
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		renameCalled.Store(true)
		return PhaseResult{}
	})
	startRunner(t, runner)

	task := model.NewAddTask(&model.Torrent{Link: "err-link", Name: "err"}, model.NewBangumi())
	runner.Submit(task)

	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})
	if task.CurrentPhase != model.PhaseFailed {
		t.Fatalf("task.CurrentPhase = %v, want PhaseFailed", task.CurrentPhase)
	}
	if task.ErrorMsg != "auth failed" {
		t.Fatalf("task.ErrorMsg = %q, want %q", task.ErrorMsg, "auth failed")
	}
	if renameCalled.Load() {
		t.Fatal("subsequent phase handler should not run after Err")
	}
}

func TestCancelReleasesDownloadSlotAndDoesNotCorruptResubmittedTask(t *testing.T) {
	runner := New(2, 1)
	oldStarted := make(chan struct{})
	oldRelease := make(chan struct{})
	newStarted := make(chan struct{})
	newRelease := make(chan struct{})

	oldTask := model.NewAddTask(&model.Torrent{Link: "same-link", Name: "old"}, model.NewBangumi())
	newTask := model.NewAddTask(&model.Torrent{Link: "same-link", Name: "new"}, model.NewBangumi())

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task == oldTask {
			close(oldStarted)
			<-oldRelease
			return PhaseResult{Err: errors.New("stale error")}
		}
		close(newStarted)
		<-newRelease
		return PhaseResult{}
	})
	startRunner(t, runner)

	if !runner.Submit(oldTask) {
		t.Fatal("submit oldTask failed")
	}
	select {
	case <-oldStarted:
	case <-time.After(time.Second):
		t.Fatal("oldTask did not start")
	}

	// 取消旧任务并立刻提交同 link 的新任务
	runner.Cancel("same-link")
	if !runner.Submit(newTask) {
		t.Fatal("submit replacement newTask failed")
	}

	// 放行旧任务收尾，释放其下载槽位后，新任务应顺利拿到槽位并开始执行
	close(oldRelease)
	select {
	case <-newStarted:
	case <-time.After(time.Second):
		t.Fatal("newTask did not acquire download slot and start after oldTask exited")
	}

	// 校验 active 表仍指向新任务，未被旧任务误删
	runner.mu.Lock()
	gotEntry := runner.active["same-link"]
	runner.mu.Unlock()
	if gotEntry == nil || gotEntry.task != newTask {
		t.Fatalf("active[same-link] = %v, want newTask %p", gotEntry, newTask)
	}

	close(newRelease)
	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})
}

func TestCancelWhileSleepingReleasesDownloadSlotImmediately(t *testing.T) {
	runner := New(2, 1)
	entered := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		select {
		case <-entered:
		default:
			close(entered)
		}
		return PhaseResult{PollAfter: time.Hour}
	})
	startRunner(t, runner)

	runner.Submit(model.NewAddTask(&model.Torrent{Link: "sleep-link", Name: "sleep"}, model.NewBangumi()))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler did not run")
	}
	waitUntil(t, time.Second, func() bool {
		return len(runner.downloadSem) == 1
	})

	runner.Cancel("sleep-link")
	waitUntil(t, time.Second, func() bool {
		return activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})
}

func TestBatchPhaseDebouncesAndAdvancesToNextPhase(t *testing.T) {
	runner := New(4, 3)
	runner.batchDebounce = 30 * time.Millisecond

	var batchCalls atomic.Int32
	var renamed atomic.Int32
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		batchCalls.Add(1)
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			results[tk] = PhaseResult{}
		}
		return results
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		renamed.Add(1)
		return PhaseResult{}
	})
	startRunner(t, runner)

	for i := range 3 {
		runner.Submit(model.NewAddTask(
			&model.Torrent{Link: fmt.Sprintf("torrent-%d", i), Name: fmt.Sprintf("torrent %d", i)},
			model.NewBangumi(),
		))
	}

	waitUntil(t, 2*time.Second, func() bool {
		return renamed.Load() == 3 && activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})

	if got := batchCalls.Load(); got != 1 {
		t.Fatalf("batchCalls = %d, want 1 (debounced into single batch)", got)
	}
}

func TestBatchPhasePollAfterRetriesAndTerminatesOnErr(t *testing.T) {
	runner := New(4, 2)
	runner.batchDebounce = 10 * time.Millisecond

	var batchCalls atomic.Int32
	var renamed atomic.Int32
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		call := batchCalls.Add(1)
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			if tk.Torrent.Link == "bad-torrent" {
				results[tk] = PhaseResult{Err: errors.New("offline error")}
				continue
			}
			if call == 1 {
				results[tk] = PhaseResult{PollAfter: 20 * time.Millisecond}
			} else {
				results[tk] = PhaseResult{}
			}
		}
		return results
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		renamed.Add(1)
		return PhaseResult{}
	})
	startRunner(t, runner)

	badTask := model.NewAddTask(&model.Torrent{Link: "bad-torrent", Name: "bad"}, model.NewBangumi())
	goodTask := model.NewAddTask(&model.Torrent{Link: "good-torrent", Name: "good"}, model.NewBangumi())
	runner.Submit(badTask)
	runner.Submit(goodTask)

	waitUntil(t, 2*time.Second, func() bool {
		return renamed.Load() == 1 && activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})

	if badTask.CurrentPhase != model.PhaseFailed {
		t.Fatalf("badTask.CurrentPhase = %v, want PhaseFailed", badTask.CurrentPhase)
	}
	if badTask.ErrorMsg != "offline error" {
		t.Fatalf("badTask.ErrorMsg = %q, want %q", badTask.ErrorMsg, "offline error")
	}
	if batchCalls.Load() < 2 {
		t.Fatalf("batchCalls = %d, want >= 2", batchCalls.Load())
	}
}

func TestBatchPhaseReleasesExpiredDownloadSlot(t *testing.T) {
	runner := New(4, 1)
	runner.batchDebounce = 10 * time.Millisecond
	runner.slotTimeout = 25 * time.Millisecond

	var addedSecond atomic.Bool
	var finishAll atomic.Bool
	var renamed atomic.Int32

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task.Torrent.Link == "second" {
			addedSecond.Store(true)
		}
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			if finishAll.Load() {
				results[tk] = PhaseResult{}
			} else {
				results[tk] = PhaseResult{PollAfter: 15 * time.Millisecond}
			}
		}
		return results
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		renamed.Add(1)
		return PhaseResult{}
	})
	startRunner(t, runner)

	runner.Submit(model.NewAddTask(&model.Torrent{Link: "first", Name: "first"}, model.NewBangumi()))
	runner.Submit(model.NewAddTask(&model.Torrent{Link: "second", Name: "second"}, model.NewBangumi()))

	// 第一个任务槽位超时后应自动让位，第二个任务能够进入 PhaseAdding
	waitUntil(t, 2*time.Second, func() bool {
		return addedSecond.Load()
	})

	// 放行两个任务全部完成，确认超时已释放的槽位不会重复归还导致阻塞/计数错误
	finishAll.Store(true)
	waitUntil(t, 2*time.Second, func() bool {
		return renamed.Load() == 2 && activeCount(runner) == 0 && len(runner.downloadSem) == 0
	})
}

func TestBatchPhaseCancelDuringHandlerDoesNotCorruptResubmittedTask(t *testing.T) {
	runner := New(2, 2)
	runner.batchDebounce = 5 * time.Millisecond

	started := make(chan struct{})
	finish := make(chan struct{})
	newChecked := make(chan struct{})
	oldTask := model.NewAddTask(&model.Torrent{Link: "torrent", Name: "old"}, model.NewBangumi())
	oldTask.CurrentPhase = model.PhaseDownloading
	newTask := model.NewAddTask(&model.Torrent{Link: "torrent", Name: "new"}, model.NewBangumi())
	newTask.CurrentPhase = model.PhaseDownloading

	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			if tk == oldTask {
				close(started)
				<-finish
				results[tk] = PhaseResult{Err: errors.New("stale failure")}
			} else {
				select {
				case <-newChecked:
				default:
					close(newChecked)
				}
				results[tk] = PhaseResult{PollAfter: time.Hour}
			}
		}
		return results
	})
	startRunner(t, runner)

	runner.Submit(oldTask)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("batch handler did not start")
	}

	runner.Cancel("torrent")
	if !runner.Submit(newTask) {
		t.Fatal("submit replacement task failed")
	}

	close(finish)
	select {
	case <-newChecked:
	case <-time.After(time.Second):
		t.Fatal("replacement task was not processed by batch handler")
	}

	runner.mu.Lock()
	got := runner.active["torrent"]
	runner.mu.Unlock()
	if got == nil || got.task != newTask {
		t.Fatalf("active[torrent] = %v, want replacement %p", got, newTask)
	}
}

func TestCancelParentContextStopsInFlightAndWaitingTasks(t *testing.T) {
	runner := New(2, 2)
	inFlightStarted := make(chan struct{})
	inFlightCanceled := make(chan struct{})
	waitingEntered := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task.Torrent.Link == "inflight" {
			close(inFlightStarted)
			<-ctx.Done()
			close(inFlightCanceled)
			return PhaseResult{Err: ctx.Err()}
		}
		close(waitingEntered)
		return PhaseResult{PollAfter: time.Hour}
	})

	ctx, cancel := context.WithCancel(context.Background())
	runner.Start(ctx)

	inFlightTask := model.NewAddTask(&model.Torrent{Link: "inflight", Name: "inflight"}, model.NewBangumi())
	waitingTask := model.NewAddTask(&model.Torrent{Link: "waiting", Name: "waiting"}, model.NewBangumi())
	runner.Submit(inFlightTask)
	runner.Submit(waitingTask)

	select {
	case <-inFlightStarted:
	case <-time.After(time.Second):
		t.Fatal("in-flight handler did not start")
	}
	select {
	case <-waitingEntered:
	case <-time.After(time.Second):
		t.Fatal("waiting handler did not start")
	}

	cancel()

	select {
	case <-inFlightCanceled:
	case <-time.After(time.Second):
		t.Fatal("in-flight task did not receive cancel signal")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Wait()
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runner.Wait did not return after parent ctx cancel")
	}

	if activeCount(runner) != 0 {
		t.Fatalf("remaining active tasks = %d, want 0", activeCount(runner))
	}
	if len(runner.downloadSem) != 0 {
		t.Fatalf("remaining download slots = %d, want 0", len(runner.downloadSem))
	}
	if inFlightTask.CurrentPhase == model.PhaseFailed {
		t.Fatal("canceled task should not be marked PhaseFailed")
	}
	if runner.Submit(model.NewAddTask(&model.Torrent{Link: "after-stop", Name: "after"}, model.NewBangumi())) {
		t.Fatal("Submit after shutdown should return false")
	}
}

func TestSubmitBeforeStartReturnsFalse(t *testing.T) {
	runner := New(2, 2)
	var ran atomic.Bool
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		ran.Store(true)
		return PhaseResult{}
	})

	if runner.Submit(model.NewRenameTask(&model.Torrent{Link: "pre-submit", Name: "pre"}, model.NewBangumi())) {
		t.Fatal("Submit before Start should return false")
	}
	if activeCount(runner) != 0 {
		t.Fatalf("active count = %d, want 0", activeCount(runner))
	}
	if ran.Load() {
		t.Fatal("handler should not run before Start")
	}
}

func TestParentContextPropagatesToSingleAndBatchHandlers(t *testing.T) {
	type ctxKey struct{}
	parentCtx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "runtime-gen-1"))
	defer cancel()

	runner := New(2, 2)
	runner.batchDebounce = 5 * time.Millisecond

	var singleVal, batchVal atomic.Value
	done := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		singleVal.Store(ctx.Value(ctxKey{}))
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		batchVal.Store(ctx.Value(ctxKey{}))
		res := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			res[tk] = PhaseResult{}
		}
		return res
	})
	runner.Register(model.PhaseRenaming, func(ctx context.Context, task *model.Task) PhaseResult {
		close(done)
		return PhaseResult{}
	})

	runner.Start(parentCtx)
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})

	if !runner.Submit(model.NewAddTask(&model.Torrent{Link: "ctx-prop", Name: "ctx-prop"}, model.NewBangumi())) {
		t.Fatal("Submit after Start should succeed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("task did not finish")
	}

	if got := singleVal.Load(); got != "runtime-gen-1" {
		t.Fatalf("single handler ctx value = %v, want runtime-gen-1", got)
	}
	if got := batchVal.Load(); got != "runtime-gen-1" {
		t.Fatalf("batch handler ctx value = %v, want runtime-gen-1", got)
	}
}

func startRunner(t *testing.T, runner *TaskRunner) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	runner.Start(ctx)
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
}

func activeCount(runner *TaskRunner) int {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return len(runner.active)
}

func waitUntil(t *testing.T, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
