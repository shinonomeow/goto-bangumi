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

func TestSchedulePollsHoldingDownloadTasksWhenSlotsAreFull(t *testing.T) {
	runner := New(4, 2)
	var calls atomic.Int32
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		calls.Add(1)
		return PhaseResult{PollAfter: 10 * time.Millisecond}
	})
	startRunner(t, runner)

	for i := range 2 {
		runner.Submit(model.NewAddTask(
			&model.Torrent{Link: fmt.Sprintf("torrent-%d", i), Name: fmt.Sprintf("torrent %d", i)},
			model.NewBangumi(),
		))
	}

	waitUntil(t, time.Second, func() bool {
		return calls.Load() >= 4
	})

	for i := range 2 {
		runner.Cancel(fmt.Sprintf("torrent-%d", i))
	}
}

func TestCancelReleasesDownloadSlot(t *testing.T) {
	runner := New(2, 1)
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		return PhaseResult{PollAfter: time.Hour}
	})
	startRunner(t, runner)

	runner.Submit(model.NewAddTask(
		&model.Torrent{Link: "torrent", Name: "torrent"},
		model.NewBangumi(),
	))

	waitUntil(t, time.Second, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.downloadSlots) == 1
	})

	runner.Cancel("torrent")

	waitUntil(t, time.Second, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.downloadSlots) == 0
	})
}

func TestTaskStateTracksWorkerLifecycle(t *testing.T) {
	runner := New(1, 1)
	started := make(chan struct{})
	finish := make(chan struct{})
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		close(started)
		<-finish
		return PhaseResult{}
	})

	task := model.NewAddTask(
		&model.Torrent{Link: "torrent", Name: "torrent"},
		model.NewBangumi(),
	)
	if !runner.Submit(task) {
		t.Fatal("submit task failed")
	}

	runner.runningSem <- struct{}{}
	if picked := runner.pickTask(); picked != task {
		t.Fatalf("picked task = %p, want %p", picked, task)
	}
	if state := taskState(task); state != model.TaskStateQueued {
		t.Fatalf("state after pick = %v, want queued", state)
	}
	if picked := runner.pickTask(); picked != nil {
		t.Fatal("queued task was picked again")
	}

	runner.dispatch(task)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	if state := taskState(task); state != model.TaskStateRunning {
		t.Fatalf("state in handler = %v, want running", state)
	}
	if picked := runner.pickTask(); picked != nil {
		t.Fatal("running task was picked again")
	}

	close(finish)
	runner.wg.Wait()
	if state := taskState(task); state != model.TaskStateReady {
		t.Fatalf("state after worker exit = %v, want ready", state)
	}
	if task.CurrentPhase != model.PhaseDownloading {
		t.Fatalf("phase after worker exit = %v, want downloading", task.CurrentPhase)
	}
	runner.Cancel(task.Torrent.Link)
}

func TestPollAfterTransitionsWaitingTaskToReady(t *testing.T) {
	runner := New(1, 1)
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		return PhaseResult{PollAfter: 100 * time.Millisecond}
	})

	task := model.NewAddTask(
		&model.Torrent{Link: "torrent", Name: "torrent"},
		model.NewBangumi(),
	)
	task.RetryCount = 3
	if !runner.Submit(task) {
		t.Fatal("submit task failed")
	}
	runner.runningSem <- struct{}{}
	if picked := runner.pickTask(); picked != task {
		t.Fatalf("picked task = %p, want %p", picked, task)
	}
	runner.dispatch(task)
	runner.wg.Wait()

	if state := taskState(task); state != model.TaskStateWaiting {
		t.Fatalf("state after PollAfter = %v, want waiting", state)
	}
	if task.RetryCount != 3 {
		t.Fatalf("retry count after PollAfter = %d, want 3", task.RetryCount)
	}
	if picked := runner.pickTask(); picked != nil {
		t.Fatal("waiting task was picked before PollAfter elapsed")
	}

	waitUntil(t, time.Second, func() bool {
		return taskState(task) == model.TaskStateReady
	})
	if picked := runner.pickTask(); picked != task {
		t.Fatalf("picked task = %p, want ready task %p", picked, task)
	}
	runner.Cancel(task.Torrent.Link)
}

func TestOldWorkerDoesNotRemoveResubmittedTask(t *testing.T) {
	runner := New(1, 1)
	started := make(chan struct{})
	finish := make(chan struct{})
	oldTask := model.NewAddTask(
		&model.Torrent{Link: "torrent", Name: "old torrent"},
		model.NewBangumi(),
	)
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task == oldTask {
			close(started)
			<-finish
		}
		return PhaseResult{Err: errors.New("handler stopped")}
	})

	if !runner.Submit(oldTask) {
		t.Fatal("submit old task failed")
	}
	runner.runningSem <- struct{}{}
	if picked := runner.pickTask(); picked != oldTask {
		t.Fatalf("picked task = %p, want old task %p", picked, oldTask)
	}
	runner.dispatch(oldTask)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("old handler did not start")
	}

	runner.Cancel(oldTask.Torrent.Link)
	newTask := model.NewAddTask(
		&model.Torrent{Link: "torrent", Name: "new torrent"},
		model.NewBangumi(),
	)
	if !runner.Submit(newTask) {
		t.Fatal("submit replacement task failed")
	}
	if picked := runner.pickTask(); picked != newTask {
		t.Fatalf("picked task = %p, want new task %p", picked, newTask)
	}

	close(finish)
	runner.wg.Wait()

	runner.mu.Lock()
	gotTask := runner.tasks[newTask.Torrent.Link]
	gotSlot := runner.downloadSlots[newTask.Torrent.Link]
	runner.mu.Unlock()
	if gotTask != newTask {
		t.Fatalf("task after old worker exit = %p, want new task %p", gotTask, newTask)
	}
	if gotSlot != newTask {
		t.Fatalf("slot after old worker exit = %p, want new task %p", gotSlot, newTask)
	}
	runner.Cancel(newTask.Torrent.Link)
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
		return renamed.Load() == 3
	})
	waitUntil(t, time.Second, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.tasks) == 0 && len(runner.downloadSlots) == 0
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
		return renamed.Load() == 1
	})
	waitUntil(t, time.Second, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.tasks) == 0 && len(runner.downloadSlots) == 0
	})

	badTask.Lock()
	badPhase := badTask.CurrentPhase
	badState := badTask.State
	badTask.Unlock()
	if badPhase != model.PhaseFailed || badState != model.TaskStateCompleted {
		t.Fatalf("badTask = (phase=%v, state=%v), want (failed, completed)", badPhase, badState)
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
	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task.Torrent.Link == "second" {
			addedSecond.Store(true)
		}
		return PhaseResult{}
	})
	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			results[tk] = PhaseResult{PollAfter: 15 * time.Millisecond}
		}
		return results
	})

	startRunner(t, runner)

	runner.Submit(model.NewAddTask(&model.Torrent{Link: "first", Name: "first"}, model.NewBangumi()))
	runner.Submit(model.NewAddTask(&model.Torrent{Link: "second", Name: "second"}, model.NewBangumi()))

	waitUntil(t, 2*time.Second, func() bool {
		return addedSecond.Load()
	})
}

func TestBatchPhaseCancelDuringHandlerDoesNotCorruptResubmittedTask(t *testing.T) {
	runner := New(2, 2)
	runner.batchDebounce = 5 * time.Millisecond

	started := make(chan struct{})
	finish := make(chan struct{})
	oldTask := model.NewAddTask(&model.Torrent{Link: "torrent", Name: "old"}, model.NewBangumi())
	oldTask.CurrentPhase = model.PhaseDownloading

	runner.RegisterBatch(model.PhaseDownloading, func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult {
		results := make(map[*model.Task]PhaseResult, len(tasks))
		for _, tk := range tasks {
			if tk == oldTask {
				close(started)
				<-finish
				results[tk] = PhaseResult{Err: errors.New("stale failure")}
			} else {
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
	newTask := model.NewAddTask(&model.Torrent{Link: "torrent", Name: "new"}, model.NewBangumi())
	newTask.CurrentPhase = model.PhaseDownloading
	if !runner.Submit(newTask) {
		t.Fatal("submit replacement task failed")
	}

	close(finish)
	time.Sleep(30 * time.Millisecond)

	runner.mu.Lock()
	got := runner.tasks["torrent"]
	runner.mu.Unlock()
	if got != newTask {
		t.Fatalf("tasks[torrent] = %p, want replacement %p", got, newTask)
	}
}

func TestRunCancelCancelsInFlightTaskAndClearsPollTimers(t *testing.T) {
	runner := New(2, 2)
	inFlightStarted := make(chan struct{})
	inFlightCanceled := make(chan struct{})

	runner.Register(model.PhaseAdding, func(ctx context.Context, task *model.Task) PhaseResult {
		if task.Torrent.Link == "inflight" {
			close(inFlightStarted)
			<-ctx.Done()
			close(inFlightCanceled)
			return PhaseResult{Err: ctx.Err()}
		}
		return PhaseResult{PollAfter: time.Hour}
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()

	inFlightTask := model.NewAddTask(&model.Torrent{Link: "inflight", Name: "inflight"}, model.NewBangumi())
	waitingTask := model.NewAddTask(&model.Torrent{Link: "waiting", Name: "waiting"}, model.NewBangumi())
	runner.Submit(inFlightTask)
	runner.Submit(waitingTask)

	select {
	case <-inFlightStarted:
	case <-time.After(time.Second):
		t.Fatal("in-flight handler did not start")
	}
	waitUntil(t, time.Second, func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.pollTimers) == 1
	})

	cancel()

	select {
	case <-inFlightCanceled:
	case <-time.After(time.Second):
		t.Fatal("in-flight task did not receive cancel signal")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runner.Run did not exit after cancel")
	}

	runner.mu.Lock()
	remainingTimers := len(runner.pollTimers)
	runner.mu.Unlock()
	if remainingTimers != 0 {
		t.Fatalf("remaining pollTimers = %d, want 0", remainingTimers)
	}
	if inFlightTask.CurrentPhase == model.PhaseFailed {
		t.Fatalf("canceled task should not be marked PhaseFailed")
	}
	if runner.Submit(model.NewAddTask(&model.Torrent{Link: "after-stop", Name: "after"}, model.NewBangumi())) {
		t.Fatal("Submit after shutdown should return false")
	}
}

func startRunner(t *testing.T, runner *TaskRunner) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func taskState(task *model.Task) model.TaskState {
	task.Lock()
	defer task.Unlock()
	return task.State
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
