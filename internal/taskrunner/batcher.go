package taskrunner

import (
	"context"
	"time"

	"goto-bangumi/internal/model"
)

// batchMember 表示一个进入批量阶段等待结算的任务。
type batchMember struct {
	task   *model.Task
	ctx    context.Context
	result chan PhaseResult // buffer 1，仅在阶段完成或失败时发送结果
}

// phaseBatcher 管理单个批量阶段的轮询循环。
// 全部待处理任务与定时器状态仅归 run 单协程独占，不需要加锁：
//   - 无任务时休眠（0 请求）
//   - 新任务进入时按 debounce 防抖凑批（若距下次轮询超过防抖窗口则拉近到 debounce）
//   - 每轮集中调用一次 handler，完成/失败的任务移出并返回结果，其余任务按最小 PollAfter 安排下轮
type phaseBatcher struct {
	phase   model.TaskPhase
	handler BatchPhaseFunc
	joinCh  chan *batchMember
	leaveCh chan *model.Task
}

func newPhaseBatcher(phase model.TaskPhase, handler BatchPhaseFunc) *phaseBatcher {
	return &phaseBatcher{
		phase:   phase,
		handler: handler,
		joinCh:  make(chan *batchMember),
		leaveCh: make(chan *model.Task, 16),
	}
}

// wait 将任务加入本批量阶段，阻塞等待该阶段结算完成（成功推进或失败），或直到任务 ctx 被取消。
// 进入 batcher 后任务协程不再读写 task 字段，直到收到结果（所有权交回）或因取消直接退出。
func (b *phaseBatcher) wait(ctx context.Context, task *model.Task) (PhaseResult, bool) {
	m := &batchMember{
		task:   task,
		ctx:    ctx,
		result: make(chan PhaseResult, 1),
	}
	select {
	case b.joinCh <- m:
	case <-ctx.Done():
		return PhaseResult{Err: ctx.Err()}, false
	}

	select {
	case res := <-m.result:
		return res, true
	case <-ctx.Done():
		// 非阻塞通知 batchLoop 尽早摘除（即使通道满，下轮执行前也会按 m.ctx.Err() 过滤）
		select {
		case b.leaveCh <- task:
		default:
		}
		return PhaseResult{Err: ctx.Err()}, false
	}
}

// run 启动该批量阶段的独立事件循环，直到 ctx 取消退出。
func (b *phaseBatcher) run(ctx context.Context, debounce time.Duration) {
	members := make(map[*model.Task]*batchMember)
	var (
		timer    *time.Timer
		timerCh  <-chan time.Time
		nextFire time.Time
	)

	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
		timerCh = nil
		nextFire = time.Time{}
	}
	defer stopTimer()

	resetTimer := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if timer == nil {
			timer = time.NewTimer(d)
		} else {
			timer.Reset(d)
		}
		timerCh = timer.C
		nextFire = time.Now().Add(d)
	}

	for {
		select {
		case <-ctx.Done():
			return

		case m := <-b.joinCh:
			if m.ctx.Err() != nil {
				continue
			}
			members[m.task] = m
			// 新任务进入该批量阶段：空闲或距下次轮询超过防抖窗口时，拉近到 debounce 后触发
			if nextFire.IsZero() || time.Until(nextFire) > debounce {
				resetTimer(debounce)
			}

		case task := <-b.leaveCh:
			delete(members, task)
			if len(members) == 0 {
				stopTimer()
			}

		case <-timerCh:
			timerCh = nil
			nextFire = time.Time{}
			if pollAfter := b.execute(ctx, members); pollAfter > 0 {
				resetTimer(pollAfter)
			}
		}
	}
}

// execute 收集当前仍活跃的全部成员，调用一次批量 handler 并结算结果，返回下轮最小轮询间隔。
func (b *phaseBatcher) execute(ctx context.Context, members map[*model.Task]*batchMember) time.Duration {
	tasks := make([]*model.Task, 0, len(members))
	for task, m := range members {
		if m.ctx.Err() != nil {
			delete(members, task)
			continue
		}
		tasks = append(tasks, task)
	}
	if len(tasks) == 0 {
		return 0
	}

	results := b.handler(ctx, tasks)
	if ctx.Err() != nil {
		return 0
	}

	var minPoll time.Duration
	for _, task := range tasks {
		m, ok := members[task]
		if !ok {
			continue
		}
		if m.ctx.Err() != nil {
			delete(members, task)
			continue
		}

		res := results[task]
		if res.Err != nil || res.PollAfter <= 0 {
			delete(members, task)
			m.result <- res
			continue
		}
		if minPoll == 0 || res.PollAfter < minPoll {
			minPoll = res.PollAfter
		}
	}
	return minPoll
}
