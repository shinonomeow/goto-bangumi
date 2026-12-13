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

// Torrent 种子流水线任务表模型。
// 生命周期严格按 pending -> downloading -> downloaded -> completed 流转，
// 失败落入 failed（保留 FailedStage 与 ErrorMsg），用户可随时禁用为 disabled。
type Torrent struct {
	ID             uint          `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	Link           string        `gorm:"not null;uniqueIndex;column:link" json:"link"`
	AnimeID        *uint         `gorm:"index;column:anime_id" json:"anime_id,omitempty"`
	SubscriptionID *uint         `gorm:"index;column:subscription_id" json:"subscription_id,omitempty"`
	RSSID          *uint         `gorm:"index;column:rss_id" json:"rss_id,omitempty"`
	Name           string        `gorm:"not null;default:'';column:name" json:"name"`
	Homepage       string        `gorm:"not null;default:'';column:homepage" json:"homepage"`
	Subgroup       string        `gorm:"not null;default:'';column:subgroup" json:"subgroup"`
	Resolution     string        `gorm:"not null;default:'';column:resolution" json:"resolution"`
	RawEpisode     int           `gorm:"not null;default:0;column:raw_episode" json:"raw_episode"`
	Episode        int           `gorm:"not null;default:0;index;column:episode" json:"episode"`
	EpisodeEnd     *int          `gorm:"column:episode_end" json:"episode_end,omitempty"`
	IsSpecial      bool          `gorm:"not null;default:false;column:is_special" json:"is_special"`
	Version        int           `gorm:"not null;default:1;column:version" json:"version"`
	DownloadUID    string        `gorm:"not null;default:'';index;column:download_uid" json:"download_uid"`
	Status         TorrentStatus `gorm:"type:varchar(20);not null;default:'pending';index;column:status" json:"status"`
	FailedStage    string        `gorm:"not null;default:'';column:failed_stage" json:"failed_stage"`
	ErrorMsg       string        `gorm:"not null;default:'';column:error_msg" json:"error_msg"`
	PushedAt       *time.Time    `gorm:"column:pushed_at" json:"pushed_at,omitempty"`
	CreatedAt      time.Time     `gorm:"autoCreateTime;index;column:created_at" json:"created_at"`
	UpdatedAt      time.Time     `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`

	// GORM 关联对象（按需预加载）
	Anime        *Anime        `gorm:"foreignKey:AnimeID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL" json:"-"`
	Subscription *Subscription `gorm:"foreignKey:SubscriptionID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL" json:"-"`
	RSSFeed      *RSSFeed      `gorm:"foreignKey:RSSID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL" json:"-"`
}

// TableName 指定 GORM 表名为 torrents。
func (Torrent) TableName() string {
	return "torrents"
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

// EffectiveSavePath 计算该种子应投递到的保存相对路径（优先取关联规则路径，其次取番剧季默认路径）。
func (t *Torrent) EffectiveSavePath() string {
	if t == nil {
		return ""
	}
	if t.Subscription != nil {
		return t.Subscription.EffectiveSavePath(t.Anime)
	}
	if t.Anime != nil {
		return t.Anime.SavePath()
	}
	return ""
}

// EffectiveOffset 返回关联规则配置的集数偏移量（无关联规则时为 0）。
func (t *Torrent) EffectiveOffset() int {
	if t != nil && t.Subscription != nil {
		return t.Subscription.Offset
	}
	return 0
}
