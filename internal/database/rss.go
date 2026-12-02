package database

import (
	"context"

	"goto-bangumi/internal/model"

	"gorm.io/gorm"
)

// RSSDB 封装 RSSItem 表的数据库操作。
type RSSDB struct {
	gorm *gorm.DB
}

// Create 创建 RSS 项
func (r *RSSDB) Create(ctx context.Context, item *model.RSSItem) error {
	return r.gorm.WithContext(ctx).Save(item).Error
}

// Update 更新 RSS 项
func (r *RSSDB) Update(ctx context.Context, item *model.RSSItem) error {
	return r.gorm.WithContext(ctx).Save(item).Error
}

// Delete 删除 RSS 项
func (r *RSSDB) Delete(ctx context.Context, id uint) error {
	return r.gorm.WithContext(ctx).Delete(&model.RSSItem{}, id).Error
}

// GetByID 根据 ID 获取 RSS 项
func (r *RSSDB) GetByID(ctx context.Context, id uint) (*model.RSSItem, error) {
	var item model.RSSItem
	err := r.gorm.WithContext(ctx).First(&item, id).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// GetByURL 根据 URL 获取 RSS 项
func (r *RSSDB) GetByURL(ctx context.Context, url string) (*model.RSSItem, error) {
	var item model.RSSItem
	err := r.gorm.WithContext(ctx).Where("link = ?", url).First(&item).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// List 获取所有 RSS 项
func (r *RSSDB) List(ctx context.Context) ([]*model.RSSItem, error) {
	var items []*model.RSSItem
	err := r.gorm.WithContext(ctx).Find(&items).Error
	return items, err
}

// ListActive 获取所有激活的 RSS 项
func (r *RSSDB) ListActive(ctx context.Context) ([]*model.RSSItem, error) {
	var items []*model.RSSItem
	err := r.gorm.WithContext(ctx).Where("enabled = ?", true).Find(&items).Error
	return items, err
}

// SetEnabled 设置 RSS 项的启用状态
func (r *RSSDB) SetEnabled(ctx context.Context, id uint, enabled bool) error {
	return r.gorm.WithContext(ctx).Model(&model.RSSItem{}).
		Where("id = ?", id).
		Update("enabled", enabled).Error
}

// DeleteMany 批量删除指定 ID 列表的 RSS 项
func (r *RSSDB) DeleteMany(ctx context.Context, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return r.gorm.WithContext(ctx).Delete(&model.RSSItem{}, ids).Error
}

// SetEnabledMany 批量设置指定 ID 列表的 RSS 项启用状态
func (r *RSSDB) SetEnabledMany(ctx context.Context, ids []uint, enabled bool) error {
	if len(ids) == 0 {
		return nil
	}
	return r.gorm.WithContext(ctx).Model(&model.RSSItem{}).
		Where("id IN ?", ids).
		Update("enabled", enabled).Error
}
