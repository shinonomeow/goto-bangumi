package model

import "time"

// TorrentStatus 种子生命周期状态（数据库为单一事实来源）。
type TorrentStatus string

const (
	TorrentPending     TorrentStatus = "pending"     // 已入库，排队等待推送到下载器
	TorrentDownloading TorrentStatus = "downloading" // 已推送到下载器，正在监控下载进度
	TorrentDownloaded  TorrentStatus = "downloaded"  // 已下载完成，等待重命名与通知
	TorrentCompleted   TorrentStatus = "completed"   // 全部完成（已重命名，或关闭重命名并通知后直达）
	TorrentFailed      TorrentStatus = "failed"      // 某阶段不可重试失败或超过重试上限
	TorrentDisabled    TorrentStatus = "disabled"    // 用户手动禁用/跳过，不再自动处理
)

// 种子失败阶段标识，用于定位失败原因与支持精准断点重试。
const (
	StageAdding      = "adding"
	StageDownloading = "downloading"
	StageRenaming    = "renaming"
)

// Torrent 种子信息模型。
// 生命周期严格按 pending -> downloading -> downloaded -> completed 流转，
// 失败落入 failed（保留 FailedStage 与 ErrorMsg），用户可随时禁用为 disabled。
type Torrent struct {
	Link        string        `gorm:"primaryKey;column:Link" json:"link"`
	DownloadUID string        `gorm:"index;column:download_uid" json:"download_uid"`
	Name        string        `gorm:"default:'';column:name" json:"name"`
	CreatedAt   time.Time     `gorm:"autoCreateTime;index;column:created_at" json:"created_at"`
	UpdatedAt   time.Time     `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`
	PushedAt    *time.Time    `gorm:"column:pushed_at" json:"pushed_at,omitempty"`
	Status      TorrentStatus `gorm:"type:varchar(20);default:'pending';index;column:status" json:"status"`
	FailedStage string        `gorm:"default:'';column:failed_stage" json:"failed_stage"`
	ErrorMsg    string        `gorm:"default:'';column:error_msg" json:"error_msg"`
	// torrent 属于一个 bangumi
	BangumiID uint   `gorm:"index;column:bangumi_id" json:"bangumi_id"`
	Homepage  string `gorm:"column:homepage" json:"homepage"`

	// GORM 关联对象（用于预加载）
	Bangumi *Bangumi `gorm:"foreignKey:BangumiID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
}

// IsDownloaded 返回前端兼容 DTO 所需的“已下载/跳过”状态。
func (t *Torrent) IsDownloaded() bool {
	switch t.Status {
	case TorrentDownloading, TorrentDownloaded, TorrentCompleted, TorrentDisabled:
		return true
	default:
		return false
	}
}

// IsRenamed 返回前端兼容 DTO 所需的“已重命名/跳过”状态。
func (t *Torrent) IsRenamed() bool {
	return t.Status == TorrentCompleted || t.Status == TorrentDisabled
}
