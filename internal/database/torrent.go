package database

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TorrentDB 封装 torrents 种子流水线表的数据库操作。
type TorrentDB struct {
	gorm *gorm.DB
}

func normalizeTorrentDefaults(torrent *model.Torrent) {
	if torrent.Status == "" {
		torrent.Status = model.TorrentPending
	}
	if torrent.Version <= 0 {
		torrent.Version = 1
	}
	if torrent.Anime != nil && torrent.AnimeID == nil && torrent.Anime.ID > 0 {
		torrent.AnimeID = model.UintPtr(torrent.Anime.ID)
	}
	if torrent.Subscription != nil && torrent.SubscriptionID == nil && torrent.Subscription.ID > 0 {
		torrent.SubscriptionID = model.UintPtr(torrent.Subscription.ID)
	}
	if torrent.RSSFeed != nil && torrent.RSSID == nil && torrent.RSSFeed.ID > 0 {
		torrent.RSSID = model.UintPtr(torrent.RSSFeed.ID)
	}
}

// Create 创建种子（若相同 link 已存在则幂等跳过）。
func (t *TorrentDB) Create(ctx context.Context, torrent *model.Torrent) error {
	_, err := t.CreateIfNotExists(ctx, torrent)
	return err
}

// CreateIfNotExists 幂等创建种子并返回是否实际插入了新记录（已存在相同 link 时返回 false, nil）。
func (t *TorrentDB) CreateIfNotExists(ctx context.Context, torrent *model.Torrent) (bool, error) {
	normalizeTorrentDefaults(torrent)

	res := t.gorm.WithContext(ctx).
		Omit(clause.Associations).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "link"}},
			DoNothing: true,
		}).
		Create(torrent)
	if res.Error != nil {
		return false, fmt.Errorf("create torrent (link=%s): %w", torrent.Link, res.Error)
	}
	if res.RowsAffected == 0 {
		slog.Debug("[database] 种子已存在，跳过创建", "link", torrent.Link)
		return false, nil
	}
	return true, nil
}

// Update 更新已有种子记录（要求已设置主键 ID，不级联修改关联的 Anime / Subscription / RSSFeed）。
func (t *TorrentDB) Update(ctx context.Context, torrent *model.Torrent) error {
	normalizeTorrentDefaults(torrent)
	return t.gorm.WithContext(ctx).Omit(clause.Associations).Save(torrent).Error
}

// UpsertDisabled 原子将指定 link 标记为 disabled 并清空失败信息（记录不存在时插入 disabled 占位记录）。
// 对已存在的记录仅在原 Name/Homepage 为空时补填，不覆盖已有名称与下载状态元数据。
func (t *TorrentDB) UpsertDisabled(ctx context.Context, torrent *model.Torrent) error {
	normalizeTorrentDefaults(torrent)
	record := *torrent
	record.ID = 0
	record.Status = model.TorrentDisabled
	record.FailedStage = ""
	record.ErrorMsg = ""

	updates := map[string]any{
		"status":       model.TorrentDisabled,
		"failed_stage": "",
		"error_msg":    "",
		"updated_at":   time.Now(),
	}
	if record.Name != "" {
		updates["name"] = gorm.Expr("CASE WHEN name = '' THEN ? ELSE name END", record.Name)
	}
	if record.Homepage != "" {
		updates["homepage"] = gorm.Expr("CASE WHEN homepage = '' THEN ? ELSE homepage END", record.Homepage)
	}
	if record.AnimeID != nil {
		updates["anime_id"] = *record.AnimeID
	}
	if record.SubscriptionID != nil {
		updates["subscription_id"] = *record.SubscriptionID
	}
	if record.RSSID != nil {
		updates["rss_id"] = *record.RSSID
	}

	if err := t.gorm.WithContext(ctx).
		Omit(clause.Associations).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "link"}},
			DoUpdates: clause.Assignments(updates),
		}).
		Create(&record).Error; err != nil {
		return fmt.Errorf("upsert disabled torrent (link=%s): %w", record.Link, err)
	}
	return nil
}

// MarkDownloading CAS 状态流转：pending -> downloading，记录下载器 UID 与推送时间。
func (t *TorrentDB) MarkDownloading(ctx context.Context, link, duid string, pushedAt time.Time) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("link = ? AND status = ?", link, model.TorrentPending).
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
		Where("link = ? AND status = ?", link, model.TorrentDownloading).
		Update("download_uid", duid)
	if res.Error != nil {
		return false, fmt.Errorf("update torrent duid (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// MarkDownloaded CAS 状态流转：downloading -> downloaded。
func (t *TorrentDB) MarkDownloaded(ctx context.Context, link string) (bool, error) {
	res := t.gorm.WithContext(ctx).Model(&model.Torrent{}).
		Where("link = ? AND status = ?", link, model.TorrentDownloading).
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
		Where("link = ? AND status = ?", link, from).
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
		Where("link = ? AND status = ?", link, from).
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
		Where("link = ? AND status = ?", link, from).
		Updates(updates)
	if res.Error != nil {
		return false, fmt.Errorf("reset torrent status (link=%s): %w", link, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// Delete 根据 link 删除种子。
func (t *TorrentDB) Delete(ctx context.Context, link string) error {
	return t.DeleteByURL(ctx, link)
}

// DeleteByURL 根据 URL 删除种子。
func (t *TorrentDB) DeleteByURL(ctx context.Context, url string) error {
	return t.gorm.WithContext(ctx).Where("link = ?", url).Delete(&model.Torrent{}).Error
}

// DeleteByDownloadUID 根据下载 UID 删除种子。
func (t *TorrentDB) DeleteByDownloadUID(ctx context.Context, duid string) error {
	return t.gorm.WithContext(ctx).Where("download_uid = ?", duid).Delete(&model.Torrent{}).Error
}

// GetByID 根据自增主键 ID 获取种子。
func (t *TorrentDB) GetByID(ctx context.Context, id uint) (*model.Torrent, error) {
	var torrent model.Torrent
	if err := t.gorm.WithContext(ctx).First(&torrent, id).Error; err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetByURL 根据种子链接获取种子。
func (t *TorrentDB) GetByURL(ctx context.Context, url string) (*model.Torrent, error) {
	var torrent model.Torrent
	if err := t.gorm.WithContext(ctx).Where("link = ?", url).First(&torrent).Error; err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetByDownloadUID 根据下载 UID 获取种子。
func (t *TorrentDB) GetByDownloadUID(ctx context.Context, duid string) (*model.Torrent, error) {
	var torrent model.Torrent
	if err := t.gorm.WithContext(ctx).Where("download_uid = ?", duid).First(&torrent).Error; err != nil {
		return nil, err
	}
	return &torrent, nil
}

// GetWithDetails 获取 Torrent 及其关联的 Anime 与 Subscription 信息。
func (t *TorrentDB) GetWithDetails(ctx context.Context, url string) (*model.Torrent, error) {
	var torrent model.Torrent
	err := t.gorm.WithContext(ctx).
		Preload("Anime").
		Preload("Subscription").
		Where("link = ?", url).
		First(&torrent).Error
	if err != nil {
		return nil, err
	}
	return &torrent, nil
}

// List 获取所有 Torrent 记录。
func (t *TorrentDB) List(ctx context.Context) ([]*model.Torrent, error) {
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Order("id ASC").Find(&torrents).Error
	return torrents, err
}

// ListByStatusWithDetails 按状态与入库顺序查询种子并预加载关联的 Anime 与 Subscription（limit <= 0 表示不限制）。
func (t *TorrentDB) ListByStatusWithDetails(ctx context.Context, status model.TorrentStatus, limit int) ([]*model.Torrent, error) {
	q := t.gorm.WithContext(ctx).
		Preload("Anime").
		Preload("Subscription").
		Where("status = ?", status).
		Order("created_at ASC, id ASC")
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

// ListByAnimeIDs 根据番剧季 ID 列表获取关联的所有种子记录。
func (t *TorrentDB) ListByAnimeIDs(ctx context.Context, ids []uint) ([]*model.Torrent, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var torrents []*model.Torrent
	err := t.gorm.WithContext(ctx).Where("anime_id IN ?", ids).Order("episode ASC, id ASC").Find(&torrents).Error
	return torrents, err
}

// FindByLinks 单次批量查询给定链接列表中已入库的种子映射（消除逐条查询的 N+1 开销）。
func (t *TorrentDB) FindByLinks(ctx context.Context, links []string) (map[string]*model.Torrent, error) {
	if len(links) == 0 {
		return nil, nil
	}
	var existing []*model.Torrent
	if err := t.gorm.WithContext(ctx).Where("link IN ?", links).Find(&existing).Error; err != nil {
		return nil, fmt.Errorf("batch find torrents by links: %w", err)
	}
	byLink := make(map[string]*model.Torrent, len(existing))
	for _, tr := range existing {
		byLink[tr.Link] = tr
	}
	return byLink, nil
}

// CheckNew 批量筛出尚未存在于数据库中的新种子（同时去重输入切片内的重复 link）。
func (t *TorrentDB) CheckNew(ctx context.Context, torrents []*model.Torrent) ([]*model.Torrent, error) {
	if len(torrents) == 0 {
		return nil, nil
	}
	links := make([]string, 0, len(torrents))
	for _, tr := range torrents {
		if tr != nil && tr.Link != "" {
			links = append(links, tr.Link)
		}
	}
	existing, err := t.FindByLinks(ctx, links)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(torrents))
	newTorrents := make([]*model.Torrent, 0, len(torrents))
	for _, tr := range torrents {
		if tr == nil || tr.Link == "" {
			continue
		}
		if _, ok := existing[tr.Link]; ok {
			continue
		}
		if _, dup := seen[tr.Link]; dup {
			continue
		}
		seen[tr.Link] = struct{}{}
		newTorrents = append(newTorrents, tr)
	}
	return newTorrents, nil
}
