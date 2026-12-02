package download

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"strings"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/network"
)

// qbTorrentFile qBittorrent 种子文件信息
// 对应 API: /api/v2/torrents/files
type qbTorrentFile struct {
	Availability float64 `json:"availability"` // 可用性
	Index        int     `json:"index"`        // 文件索引
	IsSeed       bool    `json:"is_seed"`      // 是否做种
	Name         string  `json:"name"`         // 文件名（包含路径）
	PieceRange   []int   `json:"piece_range"`  // 分片范围 [开始, 结束]
	Priority     int     `json:"priority"`     // 优先级（0=不下载, 1=正常, 6=高, 7=最高）
	Progress     float64 `json:"progress"`     // 下载进度 (0-1)
	Size         int64   `json:"size"`         // 文件大小（字节）
}

// qbTorrentInfo qBittorrent 种子列表项信息
// 对应 API: /api/v2/torrents/info
type qbTorrentInfo struct {
	Hash         string  `json:"hash"`          // 种子唯一标识（v1 或 Hybrid 种子截取后的 v2 hash）
	InfoHashV1   string  `json:"infohash_v1"`   // BitTorrent v1 info hash
	Name         string  `json:"name"`          // 种子名称
	SavePath     string  `json:"save_path"`     // 保存路径
	State        string  `json:"state"`         // 种子状态（downloading, uploading, error, missingFiles 等）
	Progress     float64 `json:"progress"`      // 下载进度 (0-1)
	Eta          int64   `json:"eta"`           // 预计剩余时间（秒，8640000 表示无穷大）
	CompletionOn int64   `json:"completion_on"` // 完成时间（Unix 时间戳，-1 或 <=0 表示未完成）
	Category     string  `json:"category"`      // 分类
	Tags         string  `json:"tags"`          // 标签
	Size         int64   `json:"size"`          // 选中文件总大小（字节）
}

// qBittorrent WebUI API 路径定义
const (
	qbAPIAdd         = "/api/v2/torrents/add"
	qbAPIDelete      = "/api/v2/torrents/delete"
	qbAPIGetFiles    = "/api/v2/torrents/files"
	qbAPIInfo        = "/api/v2/torrents/info"
	qbAPIRenameFile  = "/api/v2/torrents/renameFile"
	qbAPISetLocation = "/api/v2/torrents/setLocation"
	qbAPIVersion     = "/api/v2/app/version"

	qbCategory = "GotoBangumi"

	qbTimeout = 10 * time.Second
	qbQPS     = 5.0 // 对应 200ms 最小请求间隔
	qbBurst   = 1
)

var _ BaseDownloader = (*QBittorrentDownloader)(nil)

// QBittorrentDownloader qBittorrent 下载器实现，复用 network.Client 进行限速、鉴权与请求管理。
type QBittorrentDownloader struct {
	client  *network.Client
	baseURL string
	config  *conf.DownloaderConfig
}

// NewQBittorrentDownloader 创建新的 qBittorrent 下载器
func NewQBittorrentDownloader() *QBittorrentDownloader {
	return &QBittorrentDownloader{}
}

// Init 初始化下载器
func (d *QBittorrentDownloader) Init(config *conf.DownloaderConfig) error {
	if config == nil {
		return fmt.Errorf("配置不能为空")
	}

	// 构建完整的 URL（添加协议前缀并去掉末尾斜杠）
	baseURL := strings.TrimSpace(config.Host)
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		if config.Ssl {
			baseURL = "https://" + baseURL
		} else {
			baseURL = "http://" + baseURL
		}
	}
	baseURL = strings.TrimRight(baseURL, "/")

	// 使用独立的 network.Client：不走全局代理，关闭缓存与传输层重试，按主机限速
	opts := []network.Option{
		network.WithTimeout(qbTimeout),
		network.WithUserAgent("goto-bangumi"),
		network.WithPerHostLimit(network.DefaultPerHostConcurrency, qbQPS, qbBurst),
		network.WithRetry(0, 0, 0),
		network.WithNoCache(),
	}

	// qBittorrent 5.2.0+ 的 API key 以 Bearer token 方式认证, 无状态, 无需登录
	if token := strings.TrimSpace(config.Token); token != "" {
		opts = append(opts, network.WithHeader("Authorization", "Bearer "+token))
	}

	// 设置 TLS 配置：如果不验证 SSL，则跳过证书验证
	if !config.Ssl {
		opts = append(opts, network.WithTLSConfig(&tls.Config{
			InsecureSkipVerify: true,
		}))
	}

	client, err := network.New(opts...)
	if err != nil {
		return fmt.Errorf("[qBittorrent] 初始化网络客户端失败: %w", err)
	}

	if d.client != nil {
		d.client.Close()
	}
	d.client = client
	d.baseURL = baseURL
	d.config = config
	return nil
}

func (d *QBittorrentDownloader) endpoint(path string, query url.Values) string {
	u := d.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// resolvePath 将入参路径解析为 qBittorrent 保存路径：空路径回退配置的 SavePath，相对路径拼接到 SavePath 下。
func (d *QBittorrentDownloader) resolvePath(p string) string {
	if p == "" {
		return d.config.SavePath
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return path.Join(d.config.SavePath, p)
}

// Check 检查连通性和 API key 是否可用 (需要 qBittorrent 5.2.0+)
func (d *QBittorrentDownloader) Check(ctx context.Context) error {
	if strings.TrimSpace(d.config.Token) == "" {
		return fmt.Errorf("[qBittorrent] API key 为空，请配置 token")
	}

	if _, err := d.client.Get(ctx, d.endpoint(qbAPIVersion, nil)); err != nil {
		// 直接透传 network 的错误标签（401/403 为 ErrConfig，404 为 ErrNotFound，网络/5xx 为 ErrTransient）
		return fmt.Errorf("[qBittorrent] 检查失败（请检查地址与 token 配置，需要 qBittorrent 5.2.0+）: %w", err)
	}
	return nil
}

// ListFiles 获取种子文件列表（qBittorrent 仅依赖 ref.Hash，Key 为相对种子目录路径）
func (d *QBittorrentDownloader) ListFiles(ctx context.Context, ref TorrentRef) ([]TorrentFile, error) {
	body, err := d.client.Get(ctx, d.endpoint(qbAPIGetFiles, url.Values{"hash": {ref.Hash}}))
	if err != nil {
		// 404 表示种子不存在，network 已标记为 ErrNotFound，直接报错暴露问题而非静默返回空列表
		return nil, fmt.Errorf("[qBittorrent] 获取文件列表 (hash=%s): %w", ref.Hash, err)
	}

	respText := string(body)
	if strings.Contains(respText, "Not Found") {
		return nil, fmt.Errorf("[qBittorrent] 找不到种子: %s", ref.Hash)
	}

	slog.Debug("[qBittorrent] 获取种子文件列表响应", "hash", ref.Hash, "response", respText)
	var files []qbTorrentFile
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("解析文件列表失败: %w", err)
	}

	result := make([]TorrentFile, 0, len(files))
	for _, file := range files {
		result = append(result, TorrentFile{
			Key:  file.Name,
			Name: path.Base(file.Name),
		})
	}
	return result, nil
}

// ListTorrents 批量获取 GotoBangumi 分类下所有种子的状态列表
// 下载器只提供纯列表并完成字段映射，不做按 hash 匹配，由上层统一检查
func (d *QBittorrentDownloader) ListTorrents(ctx context.Context) ([]*TorrentDownloadInfo, error) {
	query := url.Values{
		"category": {qbCategory},
	}

	var items []qbTorrentInfo
	if err := d.client.GetJSON(ctx, d.endpoint(qbAPIInfo, query), &items); err != nil {
		return nil, fmt.Errorf("[qBittorrent] 获取种子列表: %w", err)
	}

	result := make([]*TorrentDownloadInfo, 0, len(items))
	for _, item := range items {
		info := &TorrentDownloadInfo{
			Hash:       strings.ToLower(item.Hash),
			InfoHashV1: strings.ToLower(item.InfoHashV1),
			Name:       item.Name,
			SavePath:   item.SavePath,
			ETA:        int(item.Eta),
			Status:     DownloadStatusDownloading,
		}
		switch {
		case item.State == "error" || item.State == "missingFiles":
			info.Status = DownloadStatusError
		case item.CompletionOn > 0:
			info.Status = DownloadStatusCompleted
		}
		result = append(result, info)
	}
	return result, nil
}

// Add 添加种子
func (d *QBittorrentDownloader) Add(ctx context.Context, torrentInfo *TorrentInfo, savePath string) (string, error) {
	// 准备基础表单数据（savePath 支持相对配置根目录的子路径或绝对路径）
	resolvedPath := d.resolvePath(savePath)
	data := map[string]string{
		"savepath": resolvedPath,
		"category": qbCategory,
		"paused":   "false",
		"autoTMM":  "false",
	}

	var (
		body []byte
		err  error
	)

	// 如果有种子文件内容，作为文件上传；否则使用磁力链接
	if len(torrentInfo.File) > 0 {
		body, err = d.client.PostMultipart(ctx, d.endpoint(qbAPIAdd, nil), data, map[string][]byte{
			"torrents": torrentInfo.File,
		})
	} else {
		data["urls"] = torrentInfo.MagnetURI
		body, err = d.client.PostForm(ctx, d.endpoint(qbAPIAdd, nil), data)
	}
	if err != nil {
		return "", fmt.Errorf("[qBittorrent] 添加种子: %w", err)
	}

	respText := strings.ToLower(string(body))
	if strings.Contains(respText, "fail") {
		slog.Debug("[qBittorrent] 添加种子失败, 种子重复", "savepath", resolvedPath, "response", respText)
		return "", fmt.Errorf("[qBittorrent] 添加种子失败: %s", respText)
	}

	return strings.ToLower(torrentInfo.Hash), nil
}

// Delete 删除种子
func (d *QBittorrentDownloader) Delete(ctx context.Context, hashes []string) error {
	_, err := d.client.PostForm(ctx, d.endpoint(qbAPIDelete, nil), map[string]string{
		"hashes":      strings.Join(hashes, "|"),
		"deleteFiles": "true",
	})
	if err != nil {
		return fmt.Errorf("[qBittorrent] 删除种子: %w", err)
	}
	return nil
}

// RenameFiles 按计划批量重命名种子文件（已在种子根目录且同名的跳过）
func (d *QBittorrentDownloader) RenameFiles(ctx context.Context, ref TorrentRef, plans []RenamePlan) error {
	for _, plan := range plans {
		if plan.Key == plan.NewName {
			continue
		}

		_, err := d.client.PostForm(ctx, d.endpoint(qbAPIRenameFile, nil), map[string]string{
			"hash":    ref.Hash,
			"oldPath": plan.Key,
			"newPath": plan.NewName,
		})
		if err != nil {
			// 409 表示目标文件已存在，network 不打标签，任务终止；状态码保留在错误信息中
			return fmt.Errorf("[qBittorrent] 重命名 (%s -> %s): %w", plan.Key, plan.NewName, err)
		}
	}
	return nil
}

// Move 移动种子到新位置
func (d *QBittorrentDownloader) Move(ctx context.Context, hashes []string, newLocation string) error {
	_, err := d.client.PostForm(ctx, d.endpoint(qbAPISetLocation, nil), map[string]string{
		"hashes":   strings.Join(hashes, "|"),
		"location": newLocation,
	})
	if err != nil {
		return fmt.Errorf("[qBittorrent] 移动种子: %w", err)
	}
	return nil
}
