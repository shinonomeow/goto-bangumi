package database

import (
	"context"
	"fmt"

	"goto-bangumi/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// EpisodeDB 封装 episodes 单集进度表的数据库操作。
type EpisodeDB struct {
	gorm *gorm.DB
}

// EnsureTotal 确保指定番剧季存在 1..total 的正片单集占位记录（已存在的集数保持不变）。
func (e *EpisodeDB) EnsureTotal(ctx context.Context, animeID uint, total int) error {
	return ensureEpisodesTx(e.gorm.WithContext(ctx), animeID, total)
}

// MarkDownloaded 批量将已下载/已重命名的单集标记为已拥有（Downloaded=true），并更新文件路径、版本号与来源种子 ID。
// 若该集此前已有预置的标题或播出日期，而传入项为空，则保留原有标题和播出日期不覆盖。
func (e *EpisodeDB) MarkDownloaded(ctx context.Context, episodes ...model.Episode) error {
	if len(episodes) == 0 {
		return nil
	}
	return e.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := range episodes {
			ep := episodes[i]
			if ep.AnimeID == 0 || ep.Number <= 0 {
				continue
			}
			if ep.Version <= 0 {
				ep.Version = 1
			}
			ep.Downloaded = true

			updates := map[string]any{
				"downloaded": true,
				"version":    ep.Version,
			}
			if ep.FilePath != "" {
				updates["file_path"] = ep.FilePath
			}
			if ep.TorrentID != nil {
				updates["torrent_id"] = *ep.TorrentID
			}
			if ep.Title != "" {
				updates["title"] = ep.Title
			}
			if ep.AirDate != "" {
				updates["air_date"] = ep.AirDate
			}

			err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "anime_id"}, {Name: "is_special"}, {Name: "number"}},
				DoUpdates: clause.Assignments(updates),
			}).Create(&ep).Error
			if err != nil {
				return fmt.Errorf("mark episode downloaded (anime=%d, ep=%d): %w", ep.AnimeID, ep.Number, err)
			}
		}
		return nil
	})
}

// ListByAnimeID 获取指定番剧季的全部单集记录（按正片优先、集号升序排列）。
func (e *EpisodeDB) ListByAnimeID(ctx context.Context, animeID uint) ([]*model.Episode, error) {
	var list []*model.Episode
	err := e.gorm.WithContext(ctx).
		Where("anime_id = ?", animeID).
		Order("is_special ASC, number ASC").
		Find(&list).Error
	return list, err
}

// CountDownloadedByAnimeIDs 批量统计给定番剧季列表中已落盘的正片单集数（用于首页卡片一次查询渲染 X/Y 进度）。
func (e *EpisodeDB) CountDownloadedByAnimeIDs(ctx context.Context, animeIDs []uint) (map[uint]int, error) {
	if len(animeIDs) == 0 {
		return nil, nil
	}
	type row struct {
		AnimeID uint
		Count   int
	}
	var rows []row
	err := e.gorm.WithContext(ctx).Model(&model.Episode{}).
		Select("anime_id, COUNT(*) AS count").
		Where("anime_id IN ? AND is_special = ? AND downloaded = ?", animeIDs, false, true).
		Group("anime_id").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("count downloaded episodes: %w", err)
	}
	res := make(map[uint]int, len(rows))
	for _, r := range rows {
		res[r.AnimeID] = r.Count
	}
	return res, nil
}
