package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"gorm.io/gorm"
)

// BangumiDB 封装 Bangumi 表的数据库操作。
type BangumiDB struct {
	gorm     *gorm.DB
	createMu sync.Mutex // 防止并发创建相同 Bangumi 的互斥锁
}

// Create 创建番剧
func (b *BangumiDB) Create(bangumi *model.Bangumi) error {
	slog.Info("[database] 创建番剧", "标题", bangumi.OfficialTitle, "MikanID", bangumi.MikanID, "TmdbID", bangumi.TmdbID)
	// 加锁防止并发创建重复的 Bangumi
	b.createMu.Lock()
	defer b.createMu.Unlock()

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
	// err := b.gorm.Where("mikan_id = ? AND tmdb_id = ?", mikanID, tmdbID).First(&oldBangumi).Error
	err := b.gorm.Preload("MikanItem").
		Preload("TmdbItem").
		Preload("EpisodeMetadata").
		Where("mikan_id = ?", mikanID).
		Or("tmdb_id = ?", tmdbID).First(&oldBangumi).Error
	if err != nil && !errors.Is(err, apperrors.ErrNotFound) {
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
		return b.gorm.Save(&oldBangumi).Error
	}
	slog.Info("[database] 番剧不存在，创建新记录", "标题", bangumi.OfficialTitle)
	return b.gorm.Save(bangumi).Error
}

// Update 更新番剧
func (b *BangumiDB) Update(bangumi *model.Bangumi) error {
	return b.gorm.Save(bangumi).Error
}

// Delete 删除番剧
func (b *BangumiDB) Delete(id uint) error {
	return b.gorm.Delete(&model.Bangumi{}, id).Error
}

// GetByID 根据 ID 获取番剧
func (b *BangumiDB) GetByID(id uint) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := b.gorm.First(&bangumi, id).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// GetByOfficialTitle 根据官方标题获取番剧
func (b *BangumiDB) GetByOfficialTitle(title string) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := b.gorm.Where("official_title = ?", title).First(&bangumi).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// GetByParseTitle 根据种子标题匹配解析元数据对应的 Bangumi
func (b *BangumiDB) GetByParseTitle(ctx context.Context, torrentName string) (*model.Bangumi, error) {
	// 要求 Title 和 Group 都在 torrentName 中出现
	// title 和 group 是 torrentName 的子串
	var metaData model.EpisodeMetadata
	err := b.gorm.WithContext(ctx).Where("instr(?, title) > 0 AND instr(?, `group`) > 0", torrentName, torrentName).First(&metaData).Error
	if err != nil {
		return nil, err
	}
	// 通过 id 获取对应的 bangumi
	var bangumi model.Bangumi
	err = b.gorm.WithContext(ctx).First(&bangumi, metaData.BangumiID).Error
	if err != nil {
		slog.Debug("[GetByParseTitle]根据标题查询番剧解析器失败", "torrentName", torrentName, "error", err)
		return nil, err
	}
	return &bangumi, nil
}

// GetWithDetails 获取 Bangumi 及其关联的 TMDB、Mikan、Parse 信息
func (b *BangumiDB) GetWithDetails(ctx context.Context, id uint) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := b.gorm.WithContext(ctx).Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		First(&bangumi, id).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// List 获取所有番剧
func (b *BangumiDB) List() ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := b.gorm.Find(&bangumis).Error
	return bangumis, err
}

// ListWithDetails 获取所有 Bangumi 及其关联信息
func (b *BangumiDB) ListWithDetails(ctx context.Context) ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := b.gorm.WithContext(ctx).Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		Find(&bangumis).Error
	return bangumis, err
}

// ListAllWithDetails 获取所有番剧（含已禁用的软删除记录）及其关联信息
func (b *BangumiDB) ListAllWithDetails(ctx context.Context) ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := b.gorm.WithContext(ctx).Unscoped().
		Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		Find(&bangumis).Error
	return bangumis, err
}

// GetByIDUnscoped 根据 ID 获取番剧（包含已禁用的软删除记录）及其关联信息
func (b *BangumiDB) GetByIDUnscoped(ctx context.Context, id uint) (*model.Bangumi, error) {
	var bangumi model.Bangumi
	err := b.gorm.WithContext(ctx).Unscoped().
		Preload("TmdbItem").
		Preload("MikanItem").
		Preload("EpisodeMetadata").
		First(&bangumi, id).Error
	if err != nil {
		return nil, err
	}
	return &bangumi, nil
}

// Disable 禁用（软删除）指定 ID 的番剧规则
func (b *BangumiDB) Disable(ctx context.Context, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	return b.gorm.WithContext(ctx).Delete(&model.Bangumi{}, ids).Error
}

// Enable 启用（恢复软删除）指定 ID 的番剧规则
func (b *BangumiDB) Enable(ctx context.Context, id uint) error {
	res := b.gorm.WithContext(ctx).Unscoped().Model(&model.Bangumi{}).
		Where("id = ?", id).
		Update("deleted_at", nil)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return apperrors.New(apperrors.ErrNotFound, fmt.Sprintf("bangumi %d not found", id))
	}
	return nil
}

// HardDelete 彻底删除指定 ID 的番剧规则及其解析元数据
func (b *BangumiDB) HardDelete(ctx context.Context, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	return b.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("bangumi_id IN ?", ids).Delete(&model.EpisodeMetadata{}).Error; err != nil {
			return err
		}
		return tx.Unscoped().Delete(&model.Bangumi{}, ids).Error
	})
}

// ResetAll 清空所有番剧规则及其解析元数据
func (b *BangumiDB) ResetAll(ctx context.Context) error {
	return b.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.EpisodeMetadata{}).Error; err != nil {
			return err
		}
		return tx.Unscoped().Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.Bangumi{}).Error
	})
}
