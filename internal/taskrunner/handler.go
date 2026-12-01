package taskrunner

import (
	"context"
	"time"

	"goto-bangumi/internal/model"
)

// PhaseResult 阶段执行结果。
//
// Handler 自己决定错误是否需要重试：
//   - 需要重试时，内部处理错误并只返回 PollAfter。
//   - 不需要重试时，返回 Err，runner 会把任务标记为失败并移出调度。
type PhaseResult struct {
	Err       error         // non-nil 表示任务失败，优先级高于 PollAfter
	PollAfter time.Duration // >0 表示延迟后重新执行当前阶段
}

// PhaseFunc 阶段处理函数
type PhaseFunc func(ctx context.Context, task *model.Task) PhaseResult

// BatchPhaseFunc 批量阶段处理函数，一次调用统一处理当前处于该阶段的全部任务。
//
// 同样遵循 handler 自行消化可重试错误的约定，返回每个任务独立的 PhaseResult：
//   - Err != nil：该任务不可重试失败，runner 会立即终止并移出调度；
//   - PollAfter > 0：该任务留在当前批量阶段等待下轮检查，runner 取所有等待任务中最小的 PollAfter 作为整批轮询间隔；
//   - Err == nil && PollAfter == 0：该任务完成当前阶段，推进到下一阶段。
type BatchPhaseFunc func(ctx context.Context, tasks []*model.Task) map[*model.Task]PhaseResult
