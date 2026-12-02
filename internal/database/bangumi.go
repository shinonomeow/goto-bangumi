package database

import (
	"context"
	"log/slog"
	"sync"

	"goto-bangumi/internal/model"

	"gorm.io/gorm"
)

// ============ Bangumi 相关方法 ============

// 用于防止并发创建相同 Bangumi 的互斥锁
var bangumiCreateMutex sync.Mutex

// CreateBangumi 创建番剧
func (db *DB) CreateBangumi(bangumi *model.Bangumi) error {
	slog.Info("[database] 创建番剧", "标题", bangumi.OfficialTitle, "MikanID", bangumi.MikanID, "TmdbID", bangumi.TmdbID)
	// 加锁防止并发创建重复的 Bangumi
	bangumiCreateMutex.Lock()
	defer bangumiCreateMutex.Unlock()

	// 对于 Bangumi 要进行一个查重, 主要是看其对应的 mikanid 和 tmdbid
	// 先是看 mikanid 有的话
	var oldBangumi model.Bangumi
	var tmdbID int
	if bangumi.TmdbID != nil {
		tmdbID = *bangumi.TmdbID
	} else if bangumi.TmdbItem != nil {
		tmdbID = bangumi.TmdbItem.ID
	}
	var mikanID int
	if bangumi.MikanID != nil {
		mikanID = *bangumi.MikanID
	} else if bangumi.MikanItem != nil {
		mikanID = bangumi.MikanItem.ID
	}
	// 通过 mikanID 和 tmdbID 来查找 Bangumi
	// err := db.Where("mikan_id = ? AND tmdb_id = ?", mikanID, tmdbID).First(&oldBangumi).Error
	err := db.Preload("MikanItem").
		Preload("TmdbItem").
		Preload("EpisodeMetadata").
		Where("mikan_id = ?", mikanID).
		Or("tmdb_id = ?", tmdbID).First(&oldBangumi).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		slog.Info("[database] 查找番剧时出错", "错误", err)
		return err
	}
	if oldBangumi.ID != 0 {
		// 找到的话就更新一下 mikan, tmdb
		slog.Debug("[database] 番剧已存在，进行更新", "标题", oldBangumi.OfficialTitle)
		if oldBangumi.MikanID == nil && bangumi.MikanItem != nil {
			oldBangumi.MikanItem = bangumi.MikanItem
		}
		if oldBangumi.TmdbID == nil && bangumi.TmdbItem != nil {
			oldBangumi.TmdbItem = bangumi.TmdbItem
		}
		// 只追加不存在的 EpisodeMetadata
		existingKeys := make(map[string]struct{}, len(oldBangumi.EpisodeMetadata))
		for _, e := range oldBangumi.EpisodeMetadata {
			existingKeys[e.Key()] = struct{}{}
		}
		for _, e := range bangumi.EpisodeMetadata {
			if _, ok := existingKeys[e.Key()]; !ok {
				oldBangumi.EpisodeMetadata = append(oldBangumi.EpisodeMetadata, e)
			}
		}
		return db.Save(&oldBangumi).Error
	}
	slog.Info("[database] 番剧不存在，创建新记录", "标题", bangumi.OfficialTitle)
	return db.Save(bangumi).Error
}

// UpdateBangumi 更新番剧
func (db *DB) UpdateBangumi(bangumi *model.Bangumi) error {
	return db.Save(bangumi).Error
}

// DeleteBangumi 删除番剧
func (db *DB) DeleteBangumi(id uint) error {
	return db.Delete(&model.Bangumi{}, id).Error
}

// GetBangumiByID 根据 ID 获取番剧
func (db *DB) GetBangumiByID(id uint) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := db.First(&bangumi, id).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

func (db *DB) GetBangumiByOfficialTitle(title string) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := db.Where("official_title = ?", title).First(&bangumi).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// ListBangumi 获取所有番剧
func (db *DB) ListBangumi() ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := db.Find(&bangumis).Error
	return bangumis, err
}

// ListAllBangumiWithDetails 获取所有番剧（含已禁用的软删除记录）及其关联信息
func (db *DB) ListAllBangumiWithDetails(ctx context.Context) ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := db.WithContext(ctx).Unscoped().
		Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		Find(&bangumis).Error
	return bangumis, err
}

// GetBangumiByIDUnscoped 根据 ID 获取番剧（包含已禁用的软删除记录）及其关联信息
func (db *DB) GetBangumiByIDUnscoped(ctx context.Context, id uint) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := db.WithContext(ctx).Unscoped().
		Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		First(&bangumi, id).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// DisableBangumi 禁用（软删除）指定 ID 的番剧规则
func (db *DB) DisableBangumi(ctx context.Context, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	return db.WithContext(ctx).Delete(&model.Bangumi{}, ids).Error
}

// EnableBangumi 启用（恢复软删除）指定 ID 的番剧规则
func (db *DB) EnableBangumi(ctx context.Context, id uint) error {
	res := db.WithContext(ctx).Unscoped().Model(&model.Bangumi{}).
		Where("id = ?", id).
		Update("deleted_at", nil)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// HardDeleteBangumi 彻底删除指定 ID 的番剧规则及其解析元数据
func (db *DB) HardDeleteBangumi(ctx context.Context, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("bangumi_id IN ?", ids).Delete(&model.EpisodeMetadata{}).Error; err != nil {
			return err
		}
		return tx.Unscoped().Delete(&model.Bangumi{}, ids).Error
	})
}

// ResetAllBangumi 清空所有番剧规则及其解析元数据
func (db *DB) ResetAllBangumi(ctx context.Context) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.EpisodeMetadata{}).Error; err != nil {
			return err
		}
		return tx.Unscoped().Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.Bangumi{}).Error
	})
}

// ListTorrentsByBangumiIDs 根据番剧 ID 列表获取关联的所有种子记录
func (db *DB) ListTorrentsByBangumiIDs(ctx context.Context, ids []uint) ([]*model.Torrent, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var torrents []*model.Torrent
	err := db.WithContext(ctx).Where("bangumi_id IN ?", ids).Find(&torrents).Error
	return torrents, err
}
