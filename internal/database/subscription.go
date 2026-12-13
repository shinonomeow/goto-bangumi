package database

import (
	"context"
	"errors"
	"fmt"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SubscriptionDB 封装 subscriptions 追番规则表的数据库操作。
type SubscriptionDB struct {
	gorm *gorm.DB
}

// GetOrCreate 获取指定 (anime_id, subgroup) 的追番规则；不存在时自动创建并返回 created=true。
// 若已存在，绝不覆盖用户配置的 Enabled / Offset / Filter，仅按需回填缺失的展示快照字段。
func (s *SubscriptionDB) GetOrCreate(ctx context.Context, sub *model.Subscription) (*model.Subscription, bool, error) {
	if sub == nil || sub.AnimeID == 0 {
		return nil, false, errors.New("subscription anime_id is required")
	}

	var existing model.Subscription
	err := s.gorm.WithContext(ctx).
		Where("anime_id = ? AND subgroup = ?", sub.AnimeID, sub.Subgroup).
		First(&existing).Error
	if err == nil {
		updates := make(map[string]any)
		if existing.RSSID == nil && sub.RSSID != nil {
			updates["rss_id"] = *sub.RSSID
			existing.RSSID = sub.RSSID
		}
		if existing.Resolution == "" && sub.Resolution != "" {
			updates["resolution"] = sub.Resolution
			existing.Resolution = sub.Resolution
		}
		if existing.Subtitle == "" && sub.Subtitle != "" {
			updates["subtitle"] = sub.Subtitle
			existing.Subtitle = sub.Subtitle
		}
		if existing.SourceTag == "" && sub.SourceTag != "" {
			updates["source_tag"] = sub.SourceTag
			existing.SourceTag = sub.SourceTag
		}
		if len(updates) > 0 {
			_ = s.gorm.WithContext(ctx).Model(&existing).Updates(updates).Error
		}
		return &existing, false, nil
	}
	if !errors.Is(err, apperrors.ErrNotFound) {
		return nil, false, err
	}

	res := s.gorm.WithContext(ctx).Omit(clause.Associations).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "anime_id"}, {Name: "subgroup"}},
		DoNothing: true,
	}).Create(sub)
	if res.Error != nil {
		return nil, false, fmt.Errorf("create subscription (anime=%d, group=%q): %w", sub.AnimeID, sub.Subgroup, res.Error)
	}
	if res.RowsAffected > 0 {
		return sub, true, nil
	}

	// 并发创建竞争落败，重新查询已插入的记录
	if err := s.gorm.WithContext(ctx).
		Where("anime_id = ? AND subgroup = ?", sub.AnimeID, sub.Subgroup).
		First(&existing).Error; err != nil {
		return nil, false, err
	}
	return &existing, false, nil
}

// Create 创建新的追番规则。
func (s *SubscriptionDB) Create(ctx context.Context, sub *model.Subscription) error {
	return s.gorm.WithContext(ctx).Omit(clause.Associations).Create(sub).Error
}

// Update 更新追番规则，并在同一事务内将新的集数偏移（Offset）同步重算到关联种子的标准集数（episode = raw_episode + offset）。
func (s *SubscriptionDB) Update(ctx context.Context, sub *model.Subscription) error {
	if sub == nil || sub.ID == 0 {
		return errors.New("subscription id is required for update")
	}
	return s.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit(clause.Associations).Save(sub).Error; err != nil {
			return err
		}
		return tx.Model(&model.Torrent{}).
			Where("subscription_id = ? AND raw_episode > 0", sub.ID).
			Update("episode", gorm.Expr("raw_episode + ?", sub.Offset)).Error
	})
}

// GetByID 根据主键 ID 获取追番规则。
func (s *SubscriptionDB) GetByID(ctx context.Context, id uint) (*model.Subscription, error) {
	var sub model.Subscription
	if err := s.gorm.WithContext(ctx).Preload("RSSFeed").First(&sub, id).Error; err != nil {
		return nil, err
	}
	return &sub, nil
}

// ListByAnimeID 获取指定番剧季下挂载的全部追番规则。
func (s *SubscriptionDB) ListByAnimeID(ctx context.Context, animeID uint) ([]*model.Subscription, error) {
	var subs []*model.Subscription
	err := s.gorm.WithContext(ctx).
		Preload("RSSFeed").
		Where("anime_id = ?", animeID).
		Order("id ASC").
		Find(&subs).Error
	return subs, err
}

// SetEnabled 启用或停用单条字幕组追番规则。
func (s *SubscriptionDB) SetEnabled(ctx context.Context, id uint, enabled bool) error {
	return s.gorm.WithContext(ctx).Model(&model.Subscription{}).
		Where("id = ?", id).
		Update("enabled", enabled).Error
}

// Delete 删除指定 ID 的追番规则。
func (s *SubscriptionDB) Delete(ctx context.Context, id uint) error {
	return s.gorm.WithContext(ctx).Delete(&model.Subscription{}, id).Error
}
