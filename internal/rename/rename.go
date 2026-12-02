package rename

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/poster"
)

// Rename renames (moves) oldpath to newpath.
// 主要的流程为:
// 1. 拿到 torrent 和 bangumi 信息
// 2. 通过 torrent 的 DownloadUID 去拿到种子里面有什么文件
// 3. 遍历文件, 生成新的文件路径并调用 downloadClient 重命名
// 4. 任何下载器错误、文件列表为空或全部文件无法解析集数时直接返回错误（由上层决定是否重试，绝不静默跳过）
// 5. 成功返回 nil 后，由上层把数据库内 torrent 的状态更新为已重命名

var renameConfig = &conf.BangumiRenameConfig{}

func Init(cfg *conf.BangumiRenameConfig) {
	renameConfig = cfg
}

// Renamer 封装重命名相关操作
type Renamer struct {
	db         *database.DB
	downloader *download.DownloadClient
}

// New 创建 Renamer 实例
func New(db *database.DB, dl *download.DownloadClient) *Renamer {
	return &Renamer{db: db, downloader: dl}
}

func (r *Renamer) GetBangumi(ctx context.Context, torrent *model.Torrent) (*model.Bangumi, error) {
	return r.getBangumi(ctx, torrent)
}

func (r *Renamer) Rename(ctx context.Context, torrent *model.Torrent, bangumi *model.Bangumi) error {
	// 如果 bangumi 为空, 则从 torrent 中获取 bangumi 信息
	if bangumi == nil {
		var err error
		bangumi, err = r.getBangumi(ctx, torrent)
		if err != nil {
			slog.Error("[rename] Failed to resolve bangumi info", "name", torrent.Name, "error", err)
			return fmt.Errorf("resolve bangumi info for %s: %w", torrent.Name, err)
		}
	}
	fileList, err := r.downloader.GetTorrentFiles(ctx, torrent.DownloadUID)
	if err != nil {
		slog.Error("[rename] Failed to get torrent files", "name", torrent.Name, "duid", torrent.DownloadUID, "error", err)
		return fmt.Errorf("get torrent files (duid=%s): %w", torrent.DownloadUID, err)
	}
	if len(fileList) == 0 {
		return fmt.Errorf("no files found for torrent %s (duid=%s)", torrent.Name, torrent.DownloadUID)
	}

	var handledCount, parseFailedCount int
	for _, filePath := range fileList {
		// 从 file_path 中提取出文件名, 通过 filepath
		torrentName := filepath.Base(filePath)
		metaInfo := parser.ParseTitle(torrentName)
		// 跳过 0.5 集的文件
		if metaInfo.Point5 {
			slog.Debug("[rename] Skip renaming for 0.5 episode file", "file", torrentName)
			handledCount++
			continue
		}
		newPath := genPathWithMeta(torrentName, metaInfo, bangumi)
		if newPath == "" {
			parseFailedCount++
			continue
		}
		if newPath == filePath {
			slog.Debug("[rename] File path is the same, no need to rename", "path", filePath)
			handledCount++
			continue
		}

		// 也不用想着要加速什么的, 慢慢来就好了, 主要的还是 api 调用的时间
		// err := rename(ctx, torrent.DownloadUID, filePath, newPath)
		if err := r.downloader.Rename(ctx, torrent.DownloadUID, filePath, newPath); err != nil {
			slog.Error("[rename] Failed to rename file", "oldpath", filePath, "newpath", newPath, "error", err)
			return fmt.Errorf("rename %q to %q: %w", filePath, newPath, err)
		}
		handledCount++

		// 发送改名成功通知
		text := fmt.Sprintf("番剧名称：%s\n季度：第%d季\n更新集数：第%d集",
			bangumi.OfficialTitle, bangumi.Season, metaInfo.Episode)

		var image []byte
		if bangumi.PosterLink != "" {
			image, err = poster.Load(ctx, bangumi.PosterLink)
			if err != nil {
				slog.Error("[rename] Failed to download poster", "error", err)
			}
		}

		notification.NotificationClient.Send(ctx, &notification.Message{
			Text:  text,
			Image: image,
		})
	}

	if handledCount == 0 && parseFailedCount > 0 {
		return fmt.Errorf("failed to parse episode for all %d file(s) in %s", parseFailedCount, torrent.Name)
	}
	return nil
}

