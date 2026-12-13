package database

import (
	"context"
	"time"

	"goto-bangumi/internal/model"

	"gorm.io/gorm"
)

// RSSDB 封装 rss_feeds 表的数据库操作。
type RSSDB struct {
	gorm *gorm.DB
}

// Create 创建新的 RSS 订阅源。
func (r *RSSDB) Create(ctx context.Context, feed *model.RSSFeed) error {
	return r.gorm.WithContext(ctx).Create(feed).Error
}

// Update 更新已有的 RSS 订阅源。
func (r *RSSDB) Update(ctx context.Context, feed *model.RSSFeed) error {
	return r.gorm.WithContext(ctx).Save(feed).Error
}

// UpdateFetchStatus 记录 RSS 订阅源最近一次拉取时间与错误信息（拉取成功时 lastErr 传空字符串）。
func (r *RSSDB) UpdateFetchStatus(ctx context.Context, id uint, fetchedAt time.Time, lastErr string) error {
	if id == 0 {
		return nil
	}
	return r.gorm.WithContext(ctx).Model(&model.RSSFeed{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"last_fetched_at": fetchedAt,
			"last_error":      lastErr,
		}).Error
}

// Delete 删除指定 ID 的 RSS 订阅源。
func (r *RSSDB) Delete(ctx context.Context, id uint) error {
	return r.gorm.WithContext(ctx).Delete(&model.RSSFeed{}, id).Error
}

// DeleteMany 批量删除指定 ID 列表的 RSS 订阅源。
func (r *RSSDB) DeleteMany(ctx context.Context, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return r.gorm.WithContext(ctx).Delete(&model.RSSFeed{}, ids).Error
}

// GetByID 根据 ID 获取 RSS 订阅源。
func (r *RSSDB) GetByID(ctx context.Context, id uint) (*model.RSSFeed, error) {
	var feed model.RSSFeed
	if err := r.gorm.WithContext(ctx).First(&feed, id).Error; err != nil {
		return nil, err
	}
	return &feed, nil
}

// GetByURL 根据 URL 获取 RSS 订阅源。
func (r *RSSDB) GetByURL(ctx context.Context, url string) (*model.RSSFeed, error) {
	var feed model.RSSFeed
	if err := r.gorm.WithContext(ctx).Where("url = ?", url).First(&feed).Error; err != nil {
		return nil, err
	}
	return &feed, nil
}

// List 获取全部 RSS 订阅源。
func (r *RSSDB) List(ctx context.Context) ([]*model.RSSFeed, error) {
	var feeds []*model.RSSFeed
	err := r.gorm.WithContext(ctx).Order("id ASC").Find(&feeds).Error
	return feeds, err
}

// ListActive 获取全部处于启用状态的 RSS 订阅源。
func (r *RSSDB) ListActive(ctx context.Context) ([]*model.RSSFeed, error) {
	var feeds []*model.RSSFeed
	err := r.gorm.WithContext(ctx).Where("enabled = ?", true).Order("id ASC").Find(&feeds).Error
	return feeds, err
}

// SetEnabled 设置单个 RSS 订阅源的启用状态。
func (r *RSSDB) SetEnabled(ctx context.Context, id uint, enabled bool) error {
	return r.gorm.WithContext(ctx).Model(&model.RSSFeed{}).
		Where("id = ?", id).
		Update("enabled", enabled).Error
}

// SetEnabledMany 批量设置指定 ID 列表的 RSS 订阅源启用状态。
func (r *RSSDB) SetEnabledMany(ctx context.Context, ids []uint, enabled bool) error {
	if len(ids) == 0 {
		return nil
	}
	return r.gorm.WithContext(ctx).Model(&model.RSSFeed{}).
		Where("id IN ?", ids).
		Update("enabled", enabled).Error
}
