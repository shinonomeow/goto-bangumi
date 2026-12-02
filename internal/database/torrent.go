package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"gorm.io/gorm"
)

// TorrentDB 封装 Torrent 表的数据库操作。
type TorrentDB struct {
	gorm *gorm.DB
}

// Create 创建种子（若相同 link 已存在则跳过）
func (t *TorrentDB) Create(ctx context.Context, torrent *model.Torrent) error {
	// 先检查是否存在相同 link 的种子
	var existing model.Torrent
	err := t.gorm.WithContext(ctx).Where("link = ?", torrent.Link).First(&existing).Error
	if err == nil {
		slog.Info("[database] 种子已存在，跳过创建", "link", torrent.Link)
		return nil
	}
	// 创建新种子
	return t.gorm.WithContext(ctx).Create(torrent).Error
}

// Update 更新种子
func (t *TorrentDB) Update(ctx context.Context, torrent *model.Torrent) error {
	return t.gorm.WithContext(ctx).Save(torrent).Error
}

// AddDownload 种子标记为已下载
func (t *TorrentDB) AddDownload(ctx context.Context, link string) error {
	item := model.Torrent{}
	if err := t.gorm.WithContext(ctx).Where("link = ?", link).First(&item).Error; err != nil {
		return fmt.Errorf("mark torrent downloaded (link=%s): %w", link, err)
	}
	item.Downloaded = model.DownloadDone
	if err := t.gorm.WithContext(ctx).Save(&item).Error; err != nil {
		return fmt.Errorf("save torrent downloaded (link=%s): %w", link, err)
	}
	return nil
}

// AddError 种子标记为下载异常
func (t *TorrentDB) AddError(ctx context.Context, link string) error {
	item := model.Torrent{}
	if err := t.gorm.WithContext(ctx).Where("link = ?", link).First(&item).Error; err != nil {
		return fmt.Errorf("mark torrent error (link=%s): %w", link, err)
	}
	item.Downloaded = model.DownloadError
	if err := t.gorm.WithContext(ctx).Save(&item).Error; err != nil {
		return fmt.Errorf("save torrent error (link=%s): %w", link, err)
	}
	return nil
}

// MarkRenamed 种子标记为已重命名
func (t *TorrentDB) MarkRenamed(ctx context.Context, link string) error {
	item := model.Torrent{}
	if err := t.gorm.WithContext(ctx).Where("link = ?", link).First(&item).Error; err != nil {
		return fmt.Errorf("mark torrent renamed (link=%s): %w", link, err)
	}
	item.Renamed = true
	if err := t.gorm.WithContext(ctx).Save(&item).Error; err != nil {
		return fmt.Errorf("save torrent renamed (link=%s): %w", link, err)
	}
	return nil
}

// AddDUID 为种子添加下载 UID 并标记为已发送到下载器
func (t *TorrentDB) AddDUID(ctx context.Context, link string, guid string) error {
	item := model.Torrent{}
	if err := t.gorm.WithContext(ctx).Where("link = ?", link).First(&item).Error; err != nil {
		return fmt.Errorf("add torrent duid (link=%s): %w", link, err)
	}
	item.DownloadUID = guid
	// 标记为已发送到下载器
	item.Downloaded = model.DownloadSending
	if err := t.gorm.WithContext(ctx).Save(&item).Error; err != nil {
		return fmt.Errorf("save torrent duid (link=%s): %w", link, err)
	}
	return nil
}

// Delete 删除种子
func (t *TorrentDB) Delete(ctx context.Context, link string) error {
	return t.gorm.WithContext(ctx).Where("link = ?", link).Delete(&model.Torrent{}).Error
}

// DeleteByURL 根据 URL 删除种子
func (t *TorrentDB) DeleteByURL(ctx context.Context, url string) error {
	return t.gorm.WithContext(ctx).Where("Link = ?", url).Delete(&model.Torrent{}).Error
}

// DeleteByDownloadUID 根据下载 UID 删除种子
func (t *TorrentDB) DeleteByDownloadUID(ctx context.Context, duid string) error {
	return t.gorm.WithContext(ctx).Where("download_uid = ?", duid).Delete(&model.Torrent{}).Error
}

// GetByID 根据 ID 获取种子
func (t *TorrentDB) GetByID(ctx context.Context, id uint) (*model.Torrent, error) {
	var torrent model.Torrent
	err := t.gorm.WithContext(ctx).First(&torrent, id).Error
	if err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetByURL 根据 URL 获取种子
func (t *TorrentDB) GetByURL(ctx context.Context, url string) (*model.Torrent, error) {
	var torrent model.Torrent
	err := t.gorm.WithContext(ctx).Where("Link = ?", url).First(&torrent).Error
	if err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetByDownloadUID 根据下载 UID 获取种子
func (t *TorrentDB) GetByDownloadUID(ctx context.Context, duid string) (*model.Torrent, error) {
	var torrent model.Torrent
	err := t.gorm.WithContext(ctx).Where("download_uid = ?", duid).First(&torrent).Error
	if err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetWithDetails 获取 Torrent 及其关联的 Bangumi 信息
func (t *TorrentDB) GetWithDetails(ctx context.Context, url string) (*model.Torrent, error) {
	var torrent model.Torrent
	err := t.gorm.WithContext(ctx).Preload("Bangumi").
		Where("Link = ?", url).
		First(&torrent).Error
	if err != nil {
		return nil, err
	}
	return &torrent, nil
}

// List 获取所有 Torrent 记录
func (t *TorrentDB) List(ctx context.Context) ([]*model.Torrent, error) {
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Find(&torrents).Error
	return torrents, err
}

// ListWithDetails 获取所有 Torrent 及其关联信息
func (t *TorrentDB) ListWithDetails(ctx context.Context) ([]*model.Torrent, error) {
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Preload("Bangumi").
		Find(&torrents).Error
	return torrents, err
}

// ListByBangumi 根据番剧信息获取种子列表
func (t *TorrentDB) ListByBangumi(ctx context.Context, title string, season int, rssLink string) ([]*model.Torrent, error) {
	var bangumi model.Bangumi
	err := t.gorm.WithContext(ctx).Where("official_title = ? AND season = ? AND rss_link = ?", title, season, rssLink).First(&bangumi).Error
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var torrents []*model.Torrent
	err = t.gorm.WithContext(ctx).Where("bangumi_id = ?", bangumi.ID).Find(&torrents).Error
	return torrents, err
}

// ListByBangumiIDs 根据番剧 ID 列表获取关联的所有种子记录
func (t *TorrentDB) ListByBangumiIDs(ctx context.Context, ids []uint) ([]*model.Torrent, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Where("bangumi_id IN ?", ids).Find(&torrents).Error
	return torrents, err
}

// FindUnrenamed 查询已下载但未重命名的种子
func (t *TorrentDB) FindUnrenamed(ctx context.Context) ([]*model.Torrent, error) {
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Where("downloaded = ? AND renamed = ?", model.DownloadDone, false).
		Find(&torrents).Error
	return torrents, err
}

// CheckNew 检查新种子（不存在的种子）
func (t *TorrentDB) CheckNew(ctx context.Context, torrents []*model.Torrent) ([]*model.Torrent, error) {
	var newTorrents []*model.Torrent

	for _, torrent := range torrents {
		existing, err := t.GetByURL(ctx, torrent.Link)
		if err != nil && !errors.Is(err, apperrors.ErrNotFound) {
			return nil, fmt.Errorf("check torrent exists (link=%s): %w", torrent.Link, err)
		}
		// 不存在的种子
		if existing == nil {
			slog.Debug("[CheckNew]发现新种子", "URL", torrent.Link)
			newTorrents = append(newTorrents, torrent)
		}
	}

	return newTorrents, nil
}
