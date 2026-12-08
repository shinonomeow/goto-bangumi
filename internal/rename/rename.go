package rename

import (
	"context"
	"fmt"
	"log/slog"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/poster"
)

// Rename renames (moves) torrent files according to bangumi metadata.
// 主要的流程为:
// 1. 拿到 torrent 和 bangumi 信息，构造 TorrentRef{Hash, SavePath}
// 2. 通过 downloadClient.ListFiles 拿到种子里的文件列表（Key 为定位句柄，Name 为纯文件名）
// 3. 遍历文件解析集数，跳过 0.5 特别篇，生成批量 RenamePlan 并调用 downloadClient.RenameFiles
// 4. 重命名成功后发送通知；任何下载器错误、文件列表为空或全部文件无法解析集数时直接返回错误（由上层决定是否重试，绝不静默跳过）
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

	ref := download.TorrentRef{
		Hash:     torrent.DownloadUID,
		SavePath: bangumi.SavePath(),
	}
	fileList, err := r.downloader.ListFiles(ctx, ref)
	if err != nil {
		slog.Error("[rename] Failed to get torrent files", "name", torrent.Name, "duid", torrent.DownloadUID, "error", err)
		return fmt.Errorf("get torrent files (duid=%s): %w", torrent.DownloadUID, err)
	}
	if len(fileList) == 0 {
		return fmt.Errorf("no files found for torrent %s (duid=%s)", torrent.Name, torrent.DownloadUID)
	}

	var (
		plans            = make([]download.RenamePlan, 0, len(fileList))
		metas            = make([]*model.EpisodeMetadata, 0, len(fileList))
		skippedPoint5    int
		parseFailedCount int
	)
	for _, file := range fileList {
		metaInfo := parser.ParseTitle(file.Name)
		// 跳过 0.5 集的文件
		if metaInfo.Point5 {
			slog.Debug("[rename] Skip renaming for 0.5 episode file", "file", file.Name)
			skippedPoint5++
			continue
		}
		newName := genPathWithMeta(file.Name, metaInfo, bangumi)
		if newName == "" {
			parseFailedCount++
			continue
		}
		plans = append(plans, download.RenamePlan{
			Key:     file.Key,
			NewName: newName,
		})
		metas = append(metas, metaInfo)
	}

	if len(plans) == 0 {
		if skippedPoint5 == 0 && parseFailedCount > 0 {
			return fmt.Errorf("failed to parse episode for all %d file(s) in %s", parseFailedCount, torrent.Name)
		}
		return nil
	}

	// 也不用想着要加速什么的, 慢慢来就好了, 主要的还是 api 调用的时间
	if err := r.downloader.RenameFiles(ctx, ref, plans); err != nil {
		slog.Error("[rename] Failed to rename files", "name", torrent.Name, "duid", torrent.DownloadUID, "error", err)
		return fmt.Errorf("rename files (duid=%s): %w", torrent.DownloadUID, err)
	}

	var image []byte
	if bangumi.PosterLink != "" {
		image, err = poster.Load(ctx, bangumi.PosterLink)
		if err != nil {
			slog.Error("[rename] Failed to download poster", "error", err)
		}
	}
	for _, metaInfo := range metas {
		// 发送改名成功通知
		text := fmt.Sprintf("番剧名称：%s\n季度：第%d季\n更新集数：第%d集",
			bangumi.OfficialTitle, bangumi.Season, metaInfo.Episode)
		notification.NotificationClient.Send(ctx, &notification.Message{
			Text:  text,
			Image: image,
		})
	}
	return nil
}

// NotifyDownloaded 在关闭自动重命名时，种子下载完成后仍发送通知。
func (r *Renamer) NotifyDownloaded(ctx context.Context, torrent *model.Torrent, bangumi *model.Bangumi) {
	if torrent == nil {
		return
	}
	if bangumi == nil && r.db != nil && torrent.BangumiID > 0 {
		if b, err := r.db.Bangumi.GetByIDUnscoped(ctx, torrent.BangumiID); err == nil {
			bangumi = b
		}
	}

	var image []byte
	if bangumi != nil && bangumi.PosterLink != "" {
		var err error
		image, err = poster.Load(ctx, bangumi.PosterLink)
		if err != nil {
			slog.Error("[rename] Failed to download poster", "error", err)
		}
	}

	metaInfo := parser.ParseTitle(torrent.Name)
	var text string
	switch {
	case bangumi != nil && metaInfo != nil && metaInfo.HasEpisode():
		text = fmt.Sprintf("番剧名称：%s\n季度：第%d季\n更新集数：第%d集",
			bangumi.OfficialTitle, bangumi.Season, metaInfo.Episode)
	case bangumi != nil:
		text = fmt.Sprintf("番剧名称：%s\n季度：第%d季\n下载完成：%s",
			bangumi.OfficialTitle, bangumi.Season, torrent.Name)
	default:
		text = fmt.Sprintf("下载完成：%s", torrent.Name)
	}
	notification.NotificationClient.Send(ctx, &notification.Message{
		Text:  text,
		Image: image,
	})
}

