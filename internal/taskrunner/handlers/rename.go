package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/database"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/taskrunner"
)

// renameRetry 重命名阶段的重试策略
var renameRetry = retryPolicy{Max: 3, Delay: 15 * time.Second}

// NewRenameHandler 创建重命名处理器。
// 仅对暂时性错误（apperrors.IsRetryable）有限次重试；解析失败、文件缺失、权限/冲突等不可重试错误直接返回 Err 终止任务，
// 绝不在重命名失败时标记数据库为已重命名。
func NewRenameHandler(db *database.DB, renamer *rename.Renamer) taskrunner.PhaseFunc {
	return func(ctx context.Context, task *taskrunner.Task) taskrunner.PhaseResult {
		slog.Info("[rename handler] 开始重命名",
			"torrent", task.Torrent.Name,
			"bangumi", task.Bangumi.OfficialTitle)

		if err := renamer.Rename(ctx, task.Torrent, task.Bangumi); err != nil {
			return renameRetry.handle(task, "rename", err)
		}
		if err := ctx.Err(); err != nil {
			return taskrunner.PhaseResult{Err: err}
		}

		if err := db.Torrent.MarkRenamed(ctx, task.Torrent.Link); err != nil {
			return taskrunner.PhaseResult{Err: fmt.Errorf("update torrent renamed status: %w", err)}
		}

		slog.Info("[rename handler] 重命名完成", "torrent", task.Torrent.Name)
		return taskrunner.PhaseResult{} // 成功
	}
}
