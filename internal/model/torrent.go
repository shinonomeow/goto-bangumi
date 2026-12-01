package model

import (
	"fmt"
	"time"
)

// DownloadStatus 种子下载状态
type DownloadStatus int

const (
	DownloadNone    DownloadStatus = 0 // 未下载
	DownloadSending DownloadStatus = 1 // 已发送到下载器
	DownloadDone    DownloadStatus = 2 // 下载完成
	DownloadError   DownloadStatus = 4 // 异常/手动停止下载
)

// Torrent 种子信息模型
// Torrent 什么时候会创建 1. 发送到下载前, 然后下载后更新download 2. 重命名后更新 renamed字段
type Torrent struct {
	Link         string    `gorm:"primaryKey;column:Link" json:"link"`
	DownloadUID string    `gorm:"index;column:download_uid" json:"download_uid"`
	Name        string    `gorm:"default:'';column:name" json:"name"`
	CreatedAt   time.Time `gorm:"autoCreateTime;index;column:created_at" json:"created_at"`
	Downloaded  DownloadStatus `gorm:"default:0;column:downloaded" json:"downloaded"`
	Renamed     bool      `gorm:"default:false;column:renamed" json:"renamed"`
	// torrent 属于一个 bangumi
	BangumiID uint   `gorm:"index;column:bangumi_id" json:"bangumi_id"`
	Homepage  string `gorm:"column:homepage" json:"homepage"`

	// GORM 关联对象（用于预加载）
	Bangumi *Bangumi `gorm:"foreignKey:BangumiID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
}

// TorrentDownloadStatus 下载器中单个种子的实时状态
type TorrentDownloadStatus int

const (
	DownloadStatusUnknown     TorrentDownloadStatus = iota // 未知状态
	DownloadStatusDownloading                              // 下载中 / 排队 / 校验等未完成态
	DownloadStatusCompleted                                // 下载完成
	DownloadStatusError                                    // 下载异常 / 失败
)

// TorrentDownloadInfo 种子下载信息（各下载器 ListTorrents 返回的统一结构）
type TorrentDownloadInfo struct {
	Hash       string                `json:"hash"`
	InfoHashV1 string                `json:"infohash_v1"` // 可选：BitTorrent v1 hash（qBittorrent 提供）
	InfoHashV2 string                `json:"infohash_v2"` // 可选：BitTorrent v2 hash（qBittorrent 提供）
	Name       string                `json:"name"`
	SavePath   string                `json:"save_path"`
	Status     TorrentDownloadStatus `json:"status"`
	ETA        int                   `json:"eta"`
}

// TorrentUpdate 种子更新信息
type TorrentUpdate struct {
	Downloaded bool `json:"downloaded"`
}

// EpisodeFile 剧集文件信息（继承 Episode）
type EpisodeFile struct {
	EpisodeMetadata
	TorrentName string `json:"torrent_name"`
	Title       string `json:"title"`
	Suffix      string `json:"suffix"`
}

// SubtitleFile 字幕文件信息（继承 EpisodeFile）
type SubtitleFile struct {
	EpisodeFile
	Language string `json:"language"`
}

// TorrentInfo 种子解析信息
type TorrentInfo struct {
	Name       string
	InfoHashV1 string
	InfoHashV2 string
	MagnetURI  string
	File       []byte
}

func (t TorrentInfo) String() string {
	return fmt.Sprintf("Name: %s\n InfoHashV1: %s\n InfoHashV2: %s\n MagnetURI: %s",
		t.Name, t.InfoHashV1, t.InfoHashV2, t.MagnetURI)
}
