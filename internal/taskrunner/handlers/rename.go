package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/taskrunner"
)

const (
	renameRetryInterval = 15 * time.Second
	maxRenameRetries    = 3
)

// NewRenameHandler 创建重命名处理器。
// 仅对网络错误有限次重试；解析失败、文件缺失、权限/冲突等非网络错误直接返回 Err 终止任务，
// 绝不在重命名失败时标记数据库为已重命名。
func NewRenameHandler(db *database.DB, renamer *rename.Renamer) taskrunner.PhaseFunc {
	return func(ctx context.Context, task *model.Task) taskrunner.PhaseResult {
		slog.Info("[rename handler] 开始重命名",
			"torrent", task.Torrent.Name,
			"bangumi", task.Bangumi.OfficialTitle)

		if err := renamer.Rename(ctx, task.Torrent, task.Bangumi); err != nil {
			if apperrors.IsNetworkError(err) {
				task.RetryCount++
				if task.RetryCount <= maxRenameRetries {
					slog.Warn("[rename handler] 重命名遇到网络错误，稍后重试",
						"torrent", task.Torrent.Name,
						"attempt", task.RetryCount,
						"error", err)
					return taskrunner.PhaseResult{PollAfter: renameRetryInterval}
				}
			}
			return taskrunner.PhaseResult{Err: err}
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
