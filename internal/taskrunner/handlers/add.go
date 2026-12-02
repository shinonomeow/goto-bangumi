package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"time"

	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/taskrunner"
)

// addRetry 添加下载阶段的重试策略
var addRetry = retryPolicy{Max: 5, Delay: 10 * time.Second}

// NewAddHandler 创建添加下载处理器，将种子添加到下载器并立即记录 DownloadUID。
func NewAddHandler(db *database.DB, dl *download.DownloadClient) taskrunner.PhaseFunc {
	return func(ctx context.Context, task *taskrunner.Task) taskrunner.PhaseResult {
		savePath := genSavePath(task.Bangumi)
		hash, err := dl.Add(ctx, task.Torrent.Link, savePath)
		if err != nil {
			// 仅对暂时性错误有限次重试；配置错误、种子不存在等直接终止
			return addRetry.handle(task, "add torrent", err)
		}

		task.Torrent.DownloadUID = hash
		task.Torrent.Downloaded = model.DownloadSending
		if err := db.Torrent.AddDUID(ctx, task.Torrent.Link, hash); err != nil {
			return taskrunner.PhaseResult{Err: fmt.Errorf("update torrent duid: %w", err)}
		}

		slog.Debug("[add handler] 添加下载成功",
			"torrent", task.Torrent.Name, "duid", hash)
		return taskrunner.PhaseResult{}
	}
}

// genSavePath 根据番剧信息生成保存路径
// 路径格式: OfficialTitle (Year)/Season N
func genSavePath(bangumi *model.Bangumi) string {
	folder := bangumi.OfficialTitle
	if bangumi.Year != "" {
		folder += " (" + bangumi.Year + ")"
	}
	season := "Season " + strconv.Itoa(bangumi.Season)
	return filepath.Join(folder, season)
}
