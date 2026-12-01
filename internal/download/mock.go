package download

import (
	"context"
	"fmt"
	"sync"

	"goto-bangumi/internal/model"
)

var _ BaseDownloader = (*MockDownloader)(nil)

// mockTorrent 模拟种子的内部状态
type mockTorrent struct {
	info       *model.TorrentDownloadInfo
	files      []string
	queryCount int
}

// MockDownloader 有状态的模拟下载器，用于测试
type MockDownloader struct {
	config              *model.DownloaderConfig
	mu                  sync.RWMutex
	torrents            map[string]*mockTorrent
	completionThreshold int
}

// NewMockDownloader 创建新的模拟下载器
func NewMockDownloader() *MockDownloader {
	return &MockDownloader{
		completionThreshold: 3,
	}
}

// Init 初始化下载器，加载预置数据
func (d *MockDownloader) Init(config *model.DownloaderConfig) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.config = config
	d.torrents = make(map[string]*mockTorrent)

	// 加载预置数据
	for hash, info := range MockTorrentInfos {
		files := MockFiles[hash]
		status := info.Status
		if status == model.DownloadStatusUnknown {
			status = model.DownloadStatusCompleted
		}
		d.torrents[hash] = &mockTorrent{
			info: &model.TorrentDownloadInfo{
				Hash:     hash,
				Name:     hash,
				Status:   status,
				ETA:      info.ETA,
				SavePath: info.SavePath,
			},
			files:      files,
			queryCount: d.completionThreshold, // 预置数据初始即完成
		}
	}
	return nil
}

// Check 检查下载器状态
func (d *MockDownloader) Check(ctx context.Context) error {
	return nil
}

// Add 添加种子
func (d *MockDownloader) Add(ctx context.Context, torrentInfo *model.TorrentInfo, savePath string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	mt := &mockTorrent{
		info: &model.TorrentDownloadInfo{
			Name:     torrentInfo.Name,
			Status:   model.DownloadStatusDownloading,
			ETA:      300,
			SavePath: savePath,
		},
		files:      []string{fmt.Sprintf("[Mock] %s.mp4", torrentInfo.Name)},
		queryCount: 0,
	}

	hashes := extractHashes(torrentInfo)
	for _, h := range hashes {
		if mt.info.Hash == "" {
			mt.info.Hash = h
		}
		d.torrents[h] = mt // v1 和 v2 指向同一个对象
	}
	return hashes, nil
}

// Delete 删除种子
func (d *MockDownloader) Delete(ctx context.Context, hashes []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, h := range hashes {
		// 找到要删除的 torrent，同时清理所有指向同一对象的 key
		if mt, ok := d.torrents[h]; ok {
			for k, v := range d.torrents {
				if v == mt {
					delete(d.torrents, k)
				}
			}
		}
	}
	return nil
}

// ListTorrents 批量返回当前所有模拟种子的状态，并自动推进未完成种子的下载进度
func (d *MockDownloader) ListTorrents(ctx context.Context) ([]*model.TorrentDownloadInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	seen := make(map[*mockTorrent]struct{}, len(d.torrents))
	result := make([]*model.TorrentDownloadInfo, 0, len(d.torrents))
	for _, mt := range d.torrents {
		if _, ok := seen[mt]; ok {
			continue
		}
		seen[mt] = struct{}{}

		if mt.info.Status != model.DownloadStatusError {
			mt.queryCount++
			if mt.queryCount >= d.completionThreshold {
				mt.info.ETA = 0
				mt.info.Status = model.DownloadStatusCompleted
			} else {
				eta := 300 - mt.queryCount*100
				eta = max(eta, 0)
				mt.info.ETA = eta
				mt.info.Status = model.DownloadStatusDownloading
			}
		}

		// 返回副本
		result = append(result, &model.TorrentDownloadInfo{
			Hash:     mt.info.Hash,
			Name:     mt.info.Name,
			SavePath: mt.info.SavePath,
			Status:   mt.info.Status,
			ETA:      mt.info.ETA,
		})
	}
	return result, nil
}

// GetTorrentFiles 获取种子文件列表
func (d *MockDownloader) GetTorrentFiles(ctx context.Context, hash string) ([]string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	mt, ok := d.torrents[hash]
	if !ok {
		return []string{}, nil
	}
	return mt.files, nil
}

// Rename 重命名种子文件
func (d *MockDownloader) Rename(ctx context.Context, torrentHash, oldPath, newPath string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	mt, ok := d.torrents[torrentHash]
	if !ok {
		return nil
	}
	for i, f := range mt.files {
		if f == oldPath {
			mt.files[i] = newPath
			break
		}
	}
	return nil
}

// Move 移动种子到新位置
func (d *MockDownloader) Move(ctx context.Context, hashes []string, newLocation string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, h := range hashes {
		if mt, ok := d.torrents[h]; ok {
			mt.info.SavePath = newLocation
		}
	}
	return nil
}

// AddMockTorrent 手动添加测试种子数据
func (d *MockDownloader) AddMockTorrent(hash string, info *model.TorrentDownloadInfo, files []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	status := info.Status
	if status == model.DownloadStatusUnknown {
		status = model.DownloadStatusCompleted
	}
	name := info.Name
	if name == "" {
		name = hash
	}
	queryCount := 0
	if status == model.DownloadStatusCompleted {
		queryCount = d.completionThreshold
	}
	d.torrents[hash] = &mockTorrent{
		info: &model.TorrentDownloadInfo{
			Hash:     hash,
			Name:     name,
			Status:   status,
			ETA:      info.ETA,
			SavePath: info.SavePath,
		},
		files:      files,
		queryCount: queryCount,
	}
}
