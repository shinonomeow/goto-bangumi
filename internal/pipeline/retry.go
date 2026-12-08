package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/apperrors"
)

// RetryPolicy 描述单步操作对可重试错误（apperrors.IsRetryable）的有限次重试策略。
type RetryPolicy struct {
	Max   int           // 除首次执行外，最多额外重试的次数
	Delay time.Duration // 每次重试前的等待间隔
}

// retryDo 执行单步操作：仅对 apperrors.IsRetryable 的暂时性错误按策略重试；
// 遇到 ctx 取消、不可重试错误或超过重试上限时立即返回（保留原始错误链）。
func retryDo(ctx context.Context, policy RetryPolicy, op, torrentName string, fn func(context.Context) error) error {
	for attempt := 0; ; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return err
		}
		if !apperrors.IsRetryable(err) || attempt >= policy.Max {
			return fmt.Errorf("%s: %w", op, err)
		}

		slog.Warn("[pipeline] 暂时性错误，稍后重试",
			"op", op,
			"torrent", torrentName,
			"attempt", attempt+1,
			"max", policy.Max,
			"retryIn", policy.Delay,
			"error", err)

		if !sleepCtx(ctx, policy.Delay) {
			return ctx.Err()
		}
	}
}

// sleepCtx 可被 ctx 中断的等待休眠，正常到期返回 true，被取消返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
