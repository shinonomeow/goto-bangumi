package download

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"

	"goto-bangumi/internal/conf"
)

var _ BaseDownloader = (*MockDownloader)(nil)

// mockTorrent 模拟种子的内部状态
type mockTorrent struct {
	info       *TorrentDownloadInfo
	files      []string
	queryCount int
}

// MockDownloader 有状态的模拟下载器，用于测试
type MockDownloader struct {
	config              *conf.DownloaderConfig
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
func (d *MockDownloader) Init(config *conf.DownloaderConfig) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.config = config
	d.torrents = make(map[string]*mockTorrent)

	// 加载预置数据
	for hash, info := range MockTorrentInfos {
		files := append([]string(nil), MockFiles[hash]...)
		status := info.Status
		if status == DownloadStatusUnknown {
			status = DownloadStatusCompleted
		}
		d.torrents[hash] = &mockTorrent{
			info: &TorrentDownloadInfo{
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
func (d *MockDownloader) Add(ctx context.Context, torrentInfo *TorrentInfo, savePath string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	hash := strings.ToLower(torrentInfo.Hash)
	d.torrents[hash] = &mockTorrent{
		info: &TorrentDownloadInfo{
			Hash:     hash,
			Name:     torrentInfo.Name,
			Status:   DownloadStatusDownloading,
			ETA:      300,
			SavePath: savePath,
		},
		files:      []string{fmt.Sprintf("[Mock] %s.mp4", torrentInfo.Name)},
		queryCount: 0,
	}
	return hash, nil
}

// Delete 删除种子
func (d *MockDownloader) Delete(ctx context.Context, hashes []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, h := range hashes {
		delete(d.torrents, h)
	}
	return nil
}

// ListTorrents 批量返回当前所有模拟种子的状态，并自动推进未完成种子的下载进度
func (d *MockDownloader) ListTorrents(ctx context.Context) ([]*TorrentDownloadInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	result := make([]*TorrentDownloadInfo, 0, len(d.torrents))
	for _, mt := range d.torrents {
		if mt.info.Status != DownloadStatusError {
			mt.queryCount++
			if mt.queryCount >= d.completionThreshold {
				mt.info.ETA = 0
				mt.info.Status = DownloadStatusCompleted
			} else {
				eta := 300 - mt.queryCount*100
				eta = max(eta, 0)
				mt.info.ETA = eta
				mt.info.Status = DownloadStatusDownloading
			}
		}

		// 返回副本
		result = append(result, &TorrentDownloadInfo{
			Hash:     mt.info.Hash,
			Name:     mt.info.Name,
			SavePath: mt.info.SavePath,
			Status:   mt.info.Status,
			ETA:      mt.info.ETA,
		})
	}
	return result, nil
}

// ListFiles 获取种子文件列表
func (d *MockDownloader) ListFiles(ctx context.Context, ref TorrentRef) ([]TorrentFile, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	mt, ok := d.torrents[ref.Hash]
	if !ok {
		return []TorrentFile{}, nil
	}
	files := make([]TorrentFile, 0, len(mt.files))
	for _, f := range mt.files {
		files = append(files, TorrentFile{
			Key:  f,
			Name: path.Base(f),
		})
	}
	return files, nil
}

// RenameFiles 按计划批量重命名种子文件
func (d *MockDownloader) RenameFiles(ctx context.Context, ref TorrentRef, plans []RenamePlan) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	mt, ok := d.torrents[ref.Hash]
	if !ok {
		return nil
	}

	for _, plan := range plans {
		if plan.Key == plan.NewName {
			continue
		}
		for i, f := range mt.files {
			if f == plan.Key {
				mt.files[i] = plan.NewName
				break
			}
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
func (d *MockDownloader) AddMockTorrent(hash string, info *TorrentDownloadInfo, files []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	status := info.Status
	if status == DownloadStatusUnknown {
		status = DownloadStatusCompleted
	}
	name := info.Name
	if name == "" {
		name = hash
	}
	queryCount := 0
	if status == DownloadStatusCompleted {
		queryCount = d.completionThreshold
	}
	d.torrents[hash] = &mockTorrent{
		info: &TorrentDownloadInfo{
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
