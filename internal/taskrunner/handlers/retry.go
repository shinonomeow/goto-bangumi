package handlers

import (
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/taskrunner"
)

// retryPolicy 描述一个阶段对可重试错误（apperrors.IsRetryable）的处理策略。
// handler 自行处理可重试错误并只返回延迟时间；超过次数或不可重试时返回 Err，Runner 立即终止任务。
type retryPolicy struct {
	Max   int           // 连续可重试错误的最大重试次数
	Delay time.Duration // 重试间隔
}

// handle 可重试且未超过次数时累加 task.RetryCount 并返回 PollAfter，否则返回包装后的 Err 终止任务。
func (p retryPolicy) handle(task *taskrunner.Task, op string, err error) taskrunner.PhaseResult {
	if apperrors.IsRetryable(err) && task.RetryCount < p.Max {
		task.RetryCount++
		slog.Warn("[handler] 暂时性错误，稍后重试",
			"op", op,
			"torrent", task.Torrent.Name,
			"attempt", task.RetryCount,
			"max", p.Max,
			"retryIn", p.Delay,
			"error", err)
		return taskrunner.PhaseResult{PollAfter: p.Delay}
	}
	return taskrunner.PhaseResult{Err: fmt.Errorf("%s: %w", op, err)}
}
