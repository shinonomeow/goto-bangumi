package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TorrentDB 封装 Torrent 表的数据库操作。
type TorrentDB struct {
	gorm *gorm.DB
}

// Create 创建种子（若相同 link 已存在则跳过）。
func (t *TorrentDB) Create(ctx context.Context, torrent *model.Torrent) error {
	_, err := t.CreateIfNotExists(ctx, torrent)
	return err
}

// CreateIfNotExists 创建种子并返回是否实际插入了新记录（已存在时返回 false, nil）。
func (t *TorrentDB) CreateIfNotExists(ctx context.Context, torrent *model.Torrent) (bool, error) {
	if torrent.Status == "" {
		torrent.Status = model.TorrentPending
	}
	// 先检查是否存在相同 link 的种子
	var existing model.Torrent
	err := t.gorm.WithContext(ctx).Where("Link = ?", torrent.Link).First(&existing).Error
	if err == nil {
		slog.Debug("[database] 种子已存在，跳过创建", "link", torrent.Link)
		return false, nil
	}
	if !errors.Is(err, apperrors.ErrNotFound) {
		return false, fmt.Errorf("check existing torrent (link=%s): %w", torrent.Link, err)
	}
	// 创建新种子（忽略关联对象写回，避免误修改 Bangumi 表）
	if err := t.gorm.WithContext(ctx).Omit(clause.Associations).Create(torrent).Error; err != nil {
		return false, fmt.Errorf("create torrent (link=%s): %w", torrent.Link, err)
	}
	return true, nil
}

// Update 更新种子记录（不级联修改关联的 Bangumi）。
func (t *TorrentDB) Update(ctx context.Context, torrent *model.Torrent) error {
	if torrent.Status == "" {
		torrent.Status = model.TorrentPending
	}
	return t.gorm.WithContext(ctx).Omit(clause.Associations).Save(torrent).Error
}

// MarkDownloading CAS 状态流转：pending -> downloading，记录下载器 UID 与推送时间。
func (t *TorrentDB) MarkDownloading(ctx context.Context, link, duid string, pushedAt time.Time) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, model.TorrentPending).
		Updates(map[string]any{
			"status":       model.TorrentDownloading,
			"download_uid": duid,
			"pushed_at":    pushedAt,
			"failed_stage": "",
			"error_msg":    "",
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark torrent downloading (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// UpdateDownloadUID 修正 downloading 状态种子的主下载 UID（如 qBittorrent Hybrid 种子截断 v2 hash）。
func (t *TorrentDB) UpdateDownloadUID(ctx context.Context, link, duid string) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, model.TorrentDownloading).
		Update("download_uid", duid)
	if res.Error != nil {
		return false, fmt.Errorf("update torrent duid (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// MarkDownloaded CAS 状态流转：downloading -> downloaded。
func (t *TorrentDB) MarkDownloaded(ctx context.Context, link string) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, model.TorrentDownloading).
		Updates(map[string]any{
			"status":       model.TorrentDownloaded,
			"failed_stage": "",
			"error_msg":    "",
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark torrent downloaded (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// MarkCompleted CAS 状态流转：from (downloaded 或 downloading) -> completed。
func (t *TorrentDB) MarkCompleted(ctx context.Context, link string, from model.TorrentStatus) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, from).
		Updates(map[string]any{
			"status":       model.TorrentCompleted,
			"failed_stage": "",
			"error_msg":    "",
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark torrent completed (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// MarkFailed CAS 状态流转：from -> failed，记录失败阶段与错误详情。
func (t *TorrentDB) MarkFailed(ctx context.Context, link string, from model.TorrentStatus, stage, errMsg string) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, from).
		Updates(map[string]any{
			"status":       model.TorrentFailed,
			"failed_stage": stage,
			"error_msg":    errMsg,
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark torrent failed (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// MarkDisabled 将种子标记为已禁用（清空失败信息）。
func (t *TorrentDB) MarkDisabled(ctx context.Context, link string) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ?", link).
		Updates(map[string]any{
			"status":       model.TorrentDisabled,
			"failed_stage": "",
			"error_msg":    "",
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark torrent disabled (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ResetStatus CAS 重置种子状态（用于失败重试或手动重新下载）。
// clearDownload 为 true 时同时清空 download_uid 与 pushed_at。
func (t *TorrentDB) ResetStatus(ctx context.Context, link string, from, to model.TorrentStatus, clearDownload bool) (bool, error) {
	updates := map[string]any{
		"status":       to,
		"failed_stage": "",
		"error_msg":    "",
	}
	if clearDownload {
		updates["download_uid"] = ""
		updates["pushed_at"] = nil
	}
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("Link = ? AND status = ?", link, from).
		Updates(updates)
	if res.Error != nil {
		return false, fmt.Errorf("reset torrent status (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// Delete 删除种子
func (t *TorrentDB) Delete(ctx context.Context, link string) error {
	return t.gorm.WithContext(ctx).Where("Link = ?", link).Delete(&model.Torrent{}).Error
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

// ListByStatusWithBangumi 按状态按入库顺序查询种子并预加载关联的 Bangumi（limit <= 0 表示不限制）。
func (t *TorrentDB) ListByStatusWithBangumi(ctx context.Context, status model.TorrentStatus, limit int) ([]*model.Torrent, error) {
	q := t.gorm.WithContext(ctx).
		Preload("Bangumi").
		Where("status = ?", status).
		Order("created_at ASC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	var torrents []*model.Torrent
	if err := q.Find(&torrents).Error; err != nil {
		return nil, fmt.Errorf("list torrents by status %s: %w", status, err)
	}
	return torrents, nil
}

// CountByStatus 按状态统计种子数量。
func (t *TorrentDB) CountByStatus(ctx context.Context) (map[model.TorrentStatus]int64, error) {
	type row struct {
		Status model.TorrentStatus
		Count  int64
	}
	var rows []row
	if err := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Select("status, COUNT(*) AS count").
		Group("status").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count torrents by status: %w", err)
	}
	counts := make(map[model.TorrentStatus]int64, len(rows))
	for _, r := range rows {
		counts[r.Status] = r.Count
	}
	return counts, nil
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
