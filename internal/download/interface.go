package download

import (
	"context"
	"log/slog"
	"strings"

	"goto-bangumi/internal/model"
)

// BaseDownloader 定义下载器的基础接口
// 主要实现以下功能:
// 1. renamer,用以实现重命名功能 hash, old name, new name
// 2. move, 用以实现改数据后的转移
// 3. add, 用以加种子
// 4. get_info, 获取当前所有的有关种子
// 5. check, 启动时检查连通性和 token, 并刷新下载器信息
type BaseDownloader interface {
	// Init 初始化下载器
	Init(config *model.DownloaderConfig) error

	// Check 启动时调用一次, 检查主机连通性和 API token, 并刷新下载器信息
	Check(ctx context.Context) error

	// GetTorrentFiles 获取种子的所有文件列表
	GetTorrentFiles(ctx context.Context, hash string) ([]string, error)

	// GetTorrentInfo 获取单个种子的信息
	GetTorrentInfo(ctx context.Context, hash string) (*model.TorrentDownloadInfo, error)

	// TorrentsInfo 获取种子信息列表
	TorrentsInfo(ctx context.Context, statusFilter, category string, tag *string, limit int) ([]map[string]any, error)

	// Rename 重命名种子文件
	Rename(ctx context.Context, torrentHash, oldPath, newPath string) error

	// Move 移动种子到新位置
	Move(ctx context.Context, hashes []string, newLocation string) error

	// Add 添加种子
	Add(ctx context.Context, torrentInfo *model.TorrentInfo, savePath string) ([]string, error)

	// CheckHash 检查种子是否存在，返回真实的hash
	CheckHash(ctx context.Context, hash string) (string, error)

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

// extractHashes 从 TorrentInfo 提取 v1 和 v2（截取前 40 位）info hash 列表。
func extractHashes(info *model.TorrentInfo) []string {
	hashes := make([]string, 0, 2)
	if info.InfoHashV1 != "" {
		hashes = append(hashes, info.InfoHashV1)
	}
	if info.InfoHashV2 != "" {
		v2 := info.InfoHashV2
		if len(v2) > 40 {
			v2 = v2[:40]
		}
		hashes = append(hashes, v2)
	}
	return hashes
}
