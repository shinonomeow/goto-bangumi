// Package download 提供下载客户端及各下载器实现（qBittorrent / CloudDrive / Alist / Mock）
package download

import (
	"context"
	"fmt"
	"io"
	"strings"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/network"
)

// DownloadClient 下载客户端
type DownloadClient struct {
	Downloader     BaseDownloader
	SavePath       string
	downloaderType string
}

// NewDownloadClient 创建下载客户端实例
func NewDownloadClient() *DownloadClient {
	return &DownloadClient{}
}

func (c *DownloadClient) Init(config *conf.DownloaderConfig) error {
	c.SavePath = config.SavePath

	downloaderType := strings.ToLower(config.Type)
	if c.downloaderType != downloaderType || c.Downloader == nil {
		if closer, ok := c.Downloader.(io.Closer); ok {
			_ = closer.Close()
		}
		c.downloaderType = downloaderType
		c.Downloader = NewDownloader(c.downloaderType)
	}
	return c.Downloader.Init(config)
}

// Close 释放底层下载器持有的资源（如 gRPC 连接）。
func (c *DownloadClient) Close() error {
	if c == nil || c.Downloader == nil {
		return nil
	}
	if closer, ok := c.Downloader.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

// CheckConnection 启动时检查下载器的连通性和 token, 并刷新下载器信息
func (c *DownloadClient) CheckConnection(ctx context.Context) error {
	return c.Downloader.Check(ctx)
}

// Add 添加种子，返回主 info hash（统一小写）
func (c *DownloadClient) Add(ctx context.Context, url, savePath string) (string, error) {
	// 解析种子或磁力链接
	var torrentInfo *TorrentInfo
	var err error

	if !strings.HasPrefix(url, "magnet:") {
		// 下载种子文件
		networkClient := network.Default()
		respBody, err := networkClient.Get(ctx, url)
		if err != nil {
			return "", fmt.Errorf("[download client] 下载种子文件失败: %w", err)
		}

		// 解析种子文件
		torrentInfo, err = ParseTorrent(respBody)
		if err != nil {
			return "", fmt.Errorf("[download client] 解析种子文件失败: %w", err)
		}
	} else {
		// 解析磁力链接
		torrentInfo, err = ParseTorrentURL(url)
		if err != nil {
			return "", fmt.Errorf("[download client] 解析磁力链接失败: %w", err)
		}
	}

	// 3. 调用实际方法
	hash, err := c.Downloader.Add(ctx, torrentInfo, savePath)
	if err != nil {
		return "", err
	}
	// 返回主 info hash，后续由上层批量阶段通过 ListTorrents 跟踪下载状态（并在下载器主键不同时自动修正）
	return hash, nil
}

// Delete 删除种子
func (c *DownloadClient) Delete(ctx context.Context, hashes []string) error {
	return c.Downloader.Delete(ctx, hashes)
}

// RenameFiles 按计划批量重命名/整理种子文件
func (c *DownloadClient) RenameFiles(ctx context.Context, ref TorrentRef, plans []RenamePlan) error {
	for _, p := range plans {
		if p.NewName == "" || strings.ContainsAny(p.NewName, "/\\") {
			return fmt.Errorf("[download client] invalid new filename: %q", p.NewName)
		}
	}
	return c.Downloader.RenameFiles(ctx, ref, plans)
}

// Move 移动种子
func (c *DownloadClient) Move(ctx context.Context, hashes []string, location string) error {
	return c.Downloader.Move(ctx, hashes, location)
}

// ListFiles 获取种子文件列表
func (c *DownloadClient) ListFiles(ctx context.Context, ref TorrentRef) ([]TorrentFile, error) {
	return c.Downloader.ListFiles(ctx, ref)
}

// ListTorrents 批量获取下载器中的种子状态列表
func (c *DownloadClient) ListTorrents(ctx context.Context) ([]*TorrentDownloadInfo, error) {
	return c.Downloader.ListTorrents(ctx)
}
