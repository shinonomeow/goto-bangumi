package rename

import (
	"context"
	"fmt"
	"log/slog"
	"path"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/notification"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/poster"
)

// Rename 根据番剧档案（Anime）与追番规则偏移量（Subscription.Offset）重命名种子文件并记录单集落盘进度。
// 主要流程为:
// 1. 解析生效的 Anime、集数偏移量 Offset 与目标目录 SavePath，构造 TorrentRef{Hash, SavePath}
// 2. 通过 downloadClient.ListFiles 拿到种子里的文件列表（Key 为定位句柄，Name 为纯文件名）
// 3. 遍历文件解析集数，跳过 0.5 特别篇，生成批量 RenamePlan 并调用 downloadClient.RenameFiles
// 4. 重命名成功后落库更新 episodes 单集落盘记录并发送通知；任何下载器错误、文件列表为空或全部文件无法解析集数时直接返回错误
// 5. 成功返回 nil 后，由上层 pipeline 把数据库内 torrent 的状态 CAS 更新为 completed

var renameConfig = &conf.BangumiRenameConfig{}

// Init 初始化全局重命名格式配置。
func Init(cfg *conf.BangumiRenameConfig) {
	if cfg != nil {
		renameConfig = cfg
	}
}

// Renamer 封装重命名、单集落盘登记与完成通知操作。
type Renamer struct {
	db         *database.DB
	downloader *download.DownloadClient
}

// New 创建 Renamer 实例。
func New(db *database.DB, dl *download.DownloadClient) *Renamer {
	return &Renamer{db: db, downloader: dl}
}

// GetAnime 从下载器保存路径或数据库反查种子对应的番剧季档案。
func (r *Renamer) GetAnime(ctx context.Context, torrent *model.Torrent) (*model.Anime, error) {
	return r.getAnime(ctx, torrent)
}

func (r *Renamer) resolveContext(ctx context.Context, torrent *model.Torrent, anime *model.Anime) (*model.Anime, int, string, error) {
	if anime == nil && torrent != nil {
		anime = torrent.Anime
	}
	if anime == nil && r.db != nil && torrent != nil && torrent.AnimeID != nil {
		if loaded, err := r.db.Anime.GetByID(ctx, *torrent.AnimeID); err == nil {
			anime = loaded
		}
	}
	if anime == nil {
		var err error
		anime, err = r.getAnime(ctx, torrent)
		if err != nil {
			slog.Error("[rename] Failed to resolve anime info", "name", torrent.Name, "error", err)
			return nil, 0, "", fmt.Errorf("resolve anime info for %s: %w", torrent.Name, err)
		}
	}

	var sub *model.Subscription
	if torrent != nil {
		sub = torrent.Subscription
		if sub == nil && r.db != nil && torrent.SubscriptionID != nil {
			if loadedSub, err := r.db.Subscription.GetByID(ctx, *torrent.SubscriptionID); err == nil {
				sub = loadedSub
			}
		}
	}

	offset := 0
	savePath := anime.SavePath()
	if sub != nil {
		offset = sub.Offset
		savePath = sub.EffectiveSavePath(anime)
	}
	return anime, offset, savePath, nil
}

// Rename 执行种子文件批量重命名、单集进度落库与消息通知。
func (r *Renamer) Rename(ctx context.Context, torrent *model.Torrent, anime *model.Anime) error {
	anime, offset, savePath, err := r.resolveContext(ctx, torrent, anime)
	if err != nil {
		return err
	}

	ref := download.TorrentRef{
		Hash:     torrent.DownloadUID,
		SavePath: savePath,
	}
	fileList, err := r.downloader.ListFiles(ctx, ref)
	if err != nil {
		slog.Error("[rename] Failed to get torrent files", "name", torrent.Name, "duid", torrent.DownloadUID, "error", err)
		return fmt.Errorf("get torrent files (duid=%s): %w", torrent.DownloadUID, err)
	}
	if len(fileList) == 0 {
		return fmt.Errorf("no files found for torrent %s (duid=%s)", torrent.Name, torrent.DownloadUID)
	}

	type renamedEpisode struct {
		episode  int
		version  int
		filePath string
	}

	var (
		plans            = make([]download.RenamePlan, 0, len(fileList))
		completedEps     = make([]renamedEpisode, 0, len(fileList))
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
		newName, finalEpisode := genPathWithMeta(file.Name, metaInfo, anime, offset)
		if newName == "" {
			parseFailedCount++
			continue
		}
		plans = append(plans, download.RenamePlan{
			Key:     file.Key,
			NewName: newName,
		})
		completedEps = append(completedEps, renamedEpisode{
			episode:  finalEpisode,
			version:  metaInfo.EffectiveVersion(),
			filePath: path.Join(savePath, newName),
		})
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

	// 重命名在下载器侧已成功落盘，将对应单集标记为已拥有（支持单集与合集解包一次性点亮多集）
	if r.db != nil && anime.ID > 0 && len(completedEps) > 0 {
		records := make([]model.Episode, 0, len(completedEps))
		var torrentID *uint
		if torrent != nil && torrent.ID > 0 {
			torrentID = model.UintPtr(torrent.ID)
		}
		for _, ep := range completedEps {
			if ep.episode <= 0 {
				continue
			}
			records = append(records, model.Episode{
				AnimeID:    anime.ID,
				IsSpecial:  false,
				Number:     ep.episode,
				Downloaded: true,
				Version:    ep.version,
				TorrentID:  torrentID,
				FilePath:   ep.filePath,
			})
		}
		if err := r.db.Episode.MarkDownloaded(ctx, records...); err != nil {
			slog.Warn("[rename] 记录单集落盘进度失败", "anime_id", anime.ID, "error", err)
		}
	}

	var image []byte
	if posterURL := anime.EffectivePoster(); posterURL != "" {
		image, err = poster.Load(ctx, posterURL)
		if err != nil {
			slog.Error("[rename] Failed to download poster", "error", err)
		}
	}
	title := anime.EffectiveTitle()
	season := anime.EffectiveSeason()
	for _, ep := range completedEps {
		// 发送改名成功通知
		text := fmt.Sprintf("番剧名称：%s\n季度：第%d季\n更新集数：第%d集",
			title, season, ep.episode)
		notification.NotificationClient.Send(ctx, &notification.Message{
			Text:  text,
			Image: image,
		})
	}
	return nil
}

// NotifyDownloaded 在关闭自动重命名时，种子下载完成后仍登记单集进度并发送通知。
func (r *Renamer) NotifyDownloaded(ctx context.Context, torrent *model.Torrent, anime *model.Anime) {
	if torrent == nil {
		return
	}
	if anime == nil {
		anime = torrent.Anime
	}
	if anime == nil && r.db != nil && torrent.AnimeID != nil {
		if loaded, err := r.db.Anime.GetByID(ctx, *torrent.AnimeID); err == nil {
			anime = loaded
		}
	}

	// 关闭重命名直达完成时，若能确定单集集号，同样点亮 episodes 进度
	if r.db != nil && anime != nil && anime.ID > 0 && torrent.Episode > 0 && torrent.EpisodeEnd == nil {
		_ = r.db.Episode.MarkDownloaded(ctx, model.Episode{
			AnimeID:    anime.ID,
			IsSpecial:  torrent.IsSpecial,
			Number:     torrent.Episode,
			Downloaded: true,
			Version:    max(torrent.Version, 1),
			TorrentID:  model.UintPtr(torrent.ID),
		})
	}

	var image []byte
	if anime != nil {
		if posterURL := anime.EffectivePoster(); posterURL != "" {
			var err error
			image, err = poster.Load(ctx, posterURL)
			if err != nil {
				slog.Error("[rename] Failed to download poster", "error", err)
			}
		}
	}

	metaInfo := parser.ParseTitle(torrent.Name)
	epNum := torrent.Episode
	if epNum <= 0 && metaInfo != nil && metaInfo.HasEpisode() {
		epNum = metaInfo.Episode + torrent.EffectiveOffset()
	}

	var text string
	switch {
	case anime != nil && epNum > 0:
		text = fmt.Sprintf("番剧名称：%s\n季度：第%d季\n更新集数：第%d集",
			anime.EffectiveTitle(), anime.EffectiveSeason(), epNum)
	case anime != nil:
		text = fmt.Sprintf("番剧名称：%s\n季度：第%d季\n下载完成：%s",
			anime.EffectiveTitle(), anime.EffectiveSeason(), torrent.Name)
	default:
		text = fmt.Sprintf("下载完成：%s", torrent.Name)
	}
	notification.NotificationClient.Send(ctx, &notification.Message{
		Text:  text,
		Image: image,
	})
}
