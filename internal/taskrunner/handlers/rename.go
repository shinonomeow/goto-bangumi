package handlers

import (
	"context"
	"fmt"
	"log/slog"

	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/taskrunner"
)

// NewRenameHandler 创建重命名处理器
func NewRenameHandler(db *database.DB, renamer *rename.Renamer) taskrunner.PhaseFunc {
	return func(ctx context.Context, task *model.Task) taskrunner.PhaseResult {
		slog.Info("[rename handler] 开始重命名",
			"torrent", task.Torrent.Name,
			"bangumi", task.Bangumi.OfficialTitle)

		renamer.Rename(ctx, task.Torrent, task.Bangumi)
		if err := ctx.Err(); err != nil {
			return taskrunner.PhaseResult{Err: err}
		}

		if err := db.TorrentRenamed(ctx, task.Torrent.Link); err != nil {
			return taskrunner.PhaseResult{Err: fmt.Errorf("update torrent renamed status: %w", err)}
		}

		slog.Info("[rename handler] 重命名完成", "torrent", task.Torrent.Name)
		return taskrunner.PhaseResult{} // 成功
	}
}
