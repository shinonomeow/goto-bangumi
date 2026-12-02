package download

import (
	"context"
	"log/slog"
	"strings"

	"goto-bangumi/internal/conf"
)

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
	InfoHashV1 string                `json:"infohash_v1"` // 可选：BitTorrent v1 hash（qBittorrent 对 Hybrid 种子主 hash 为截断 v2 时用于反查修正）
	Name       string                `json:"name"`
	SavePath   string                `json:"save_path"`
	Status     TorrentDownloadStatus `json:"status"`
	ETA        int                   `json:"eta"`
}

// TorrentRef 定位单个种子所需的上下文信息（无状态，不依赖下载器内存缓存）
type TorrentRef struct {
	Hash     string // 种子 info hash
	SavePath string // 相对配置根目录的保存路径，如 "败犬女主太多了 (2024)/Season 1"
}

// TorrentFile 下载器中单个文件的定位句柄与纯文件名
type TorrentFile struct {
	Key  string // 不透明定位标识（qBittorrent 为相对种子路径，CloudDrive2 为完整虚拟路径；上层不应解析或拼接）
	Name string // 纯文件名（用于上层解析剧集与日志展示）
}

// RenamePlan 单条文件重命名计划
type RenamePlan struct {
	Key     string // ListFiles 返回的文件定位标识
	NewName string // 目标纯文件名（不含目录前缀）
}

// BaseDownloader 定义下载器的基础接口
// 主要实现以下功能:
// 1. listFiles / renameFiles, 按种子上下文列出文件并执行重命名/整理
// 2. move, 用以实现改数据后的转移
// 3. add, 用以加种子（savePath 为相对配置根目录的子路径或绝对路径）
// 4. list, 批量获取当前所有受管种子的状态列表（不做单 hash 检查，由上层统一匹配）
// 5. check, 启动时检查连通性和 token, 并刷新下载器信息
type BaseDownloader interface {
	// Init 初始化下载器
	Init(config *conf.DownloaderConfig) error

	// Check 启动时调用一次, 检查主机连通性和 API token, 并刷新下载器信息
	Check(ctx context.Context) error

	// ListFiles 按种子上下文获取该种子的所有文件列表
	ListFiles(ctx context.Context, ref TorrentRef) ([]TorrentFile, error)

	// ListTorrents 批量获取下载器中的种子状态列表（下载器只提供列表，不做按 hash 检查）
	ListTorrents(ctx context.Context) ([]*TorrentDownloadInfo, error)

	// RenameFiles 按计划批量重命名/整理种子文件（跳过已在目标位置且同名的项）
	RenameFiles(ctx context.Context, ref TorrentRef, plans []RenamePlan) error

	// Move 移动种子到新位置
	Move(ctx context.Context, hashes []string, newLocation string) error

	// Add 添加种子，返回主 info hash（统一小写）
	Add(ctx context.Context, torrentInfo *TorrentInfo, savePath string) (string, error)

	// Delete 删除种子
	Delete(ctx context.Context, hashes []string) error
}

// NewDownloader 创建下载器实例
// 根据 downloaderType 动态选择具体的下载器实现
// 支持的类型: "qbittorrent", "qb", "clouddrive", "clouddrive2", "mock"
func NewDownloader(downloaderType string) BaseDownloader {
	switch strings.ToLower(downloaderType) {
	case "qbittorrent", "qb":
		return NewQBittorrentDownloader()
	case "mock":
		return NewMockDownloader()
	case "clouddrive", "clouddrive2":
		return NewCloudDriveDownloader()
	default:
		slog.Warn("未知的下载器类型，使用默认的 qBittorrent 下载器", "type", downloaderType)
		return NewQBittorrentDownloader()
	}
}
