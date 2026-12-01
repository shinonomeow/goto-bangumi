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

// BatchPhaseResult 批量阶段执行结果。
//
// 同样遵循 handler 自行消化可重试错误的约定：
//   - Results 中各任务独立的 PhaseResult：
//     - Err != nil 表示该任务不可重试失败，runner 会立即终止并移出调度；
//     - PollAfter > 0 表示该任务留在当前批量阶段等待下轮检查；
//     - Err == nil && PollAfter == 0 表示该任务完成当前阶段，推进到下一阶段。
//   - 若某任务未出现在 Results 中，当整批 PollAfter > 0 时视为继续等待，否则视同完成推进。
//   - PollAfter 为本批次下一次统一轮询的延迟时间（仅当仍有任务留在当前阶段时生效）。
type BatchPhaseResult struct {
	Results   map[*model.Task]PhaseResult
	PollAfter time.Duration
}

// BatchPhaseFunc 批量阶段处理函数，一次调用统一处理当前处于该阶段的全部任务。
type BatchPhaseFunc func(ctx context.Context, tasks []*model.Task) BatchPhaseResult
