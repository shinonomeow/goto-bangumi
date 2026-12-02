package download

import (
	"context"
	"log/slog"
	"strings"

	"goto-bangumi/internal/model"
)

// BaseDownloader 定义下载器的基础接口
// 主要实现以下功能:
// 1. renamer, 用以实现重命名功能 hash, old name, new name
// 2. move, 用以实现改数据后的转移
// 3. add, 用以加种子
// 4. list, 批量获取当前所有受管种子的状态列表（不做单 hash 检查，由上层统一匹配）
// 5. check, 启动时检查连通性和 token, 并刷新下载器信息
type BaseDownloader interface {
	// Init 初始化下载器
	Init(config *model.DownloaderConfig) error

	// Check 启动时调用一次, 检查主机连通性和 API token, 并刷新下载器信息
	Check(ctx context.Context) error

	// GetTorrentFiles 获取种子的所有文件列表
	GetTorrentFiles(ctx context.Context, hash string) ([]string, error)

	// ListTorrents 批量获取下载器中的种子状态列表（下载器只提供列表，不做按 hash 检查）
	ListTorrents(ctx context.Context) ([]*model.TorrentDownloadInfo, error)

	// Rename 重命名种子文件
	Rename(ctx context.Context, torrentHash, oldPath, newPath string) error

	// Move 移动种子到新位置
	Move(ctx context.Context, hashes []string, newLocation string) error

	// Add 添加种子，返回主 info hash（统一小写）
	Add(ctx context.Context, torrentInfo *model.TorrentInfo, savePath string) (string, error)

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

// extractHash 从 TorrentInfo 提取主 info hash（统一小写）：
// 优先使用 40 位 v1 hash（qBittorrent 与 CloudDrive2/115open 均默认以 v1 为主），
// 仅当为纯 v2 种子时截取 v2 hash 前 40 位。
func extractHash(info *model.TorrentInfo) string {
	if info.InfoHashV1 != "" {
		return strings.ToLower(info.InfoHashV1)
	}
	if info.InfoHashV2 != "" {
		v2 := strings.ToLower(info.InfoHashV2)
		if len(v2) > 40 {
			return v2[:40]
		}
		return v2
	}
	return ""
}
