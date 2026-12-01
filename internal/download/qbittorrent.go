package download

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
)

// qBittorrent WebUI API 路径定义
const (
	qbAPIAdd         = "/api/v2/torrents/add"
	qbAPIDelete      = "/api/v2/torrents/delete"
	qbAPIGetFiles    = "/api/v2/torrents/files"
	qbAPIInfo        = "/api/v2/torrents/info"
	qbAPIProperties  = "/api/v2/torrents/properties"
	qbAPIRenameFile  = "/api/v2/torrents/renameFile"
	qbAPISetLocation = "/api/v2/torrents/setLocation"
	qbAPIVersion     = "/api/v2/app/version"

	qbTimeout = 10 * time.Second
	qbQPS     = 5.0 // 对应 200ms 最小请求间隔
	qbBurst   = 1
)

// QBittorrentDownloader qBittorrent 下载器实现，复用 network.Client 进行限速、鉴权与请求管理。
type QBittorrentDownloader struct {
	client  *network.Client
	baseURL string
	config  *model.DownloaderConfig
}

// NewQBittorrentDownloader 创建新的 qBittorrent 下载器
func NewQBittorrentDownloader() *QBittorrentDownloader {
	return &QBittorrentDownloader{}
}

// Init 初始化下载器
func (d *QBittorrentDownloader) Init(config *model.DownloaderConfig) error {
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

// Check 检查连通性和 API key 是否可用 (需要 qBittorrent 5.2.0+)
func (d *QBittorrentDownloader) Check(ctx context.Context) error {
	if strings.TrimSpace(d.config.Token) == "" {
		return fmt.Errorf("[qBittorrent] API key 为空，请配置 token")
	}

	if _, err := d.client.Get(ctx, d.endpoint(qbAPIVersion, nil)); err != nil {
		return classifyQBError("检查", err)
	}
	return nil
}

// GetTorrentFiles 获取种子文件列表
func (d *QBittorrentDownloader) GetTorrentFiles(ctx context.Context, hash string) ([]string, error) {
	body, err := d.client.Get(ctx, d.endpoint(qbAPIGetFiles, url.Values{"hash": {hash}}))
	if err != nil {
		// 404 表示种子不存在
		if apperrors.GetStatusCode(err) == http.StatusNotFound {
			slog.Warn("[qBittorrent] 找不到种子", "hash", hash)
			return nil, nil
		}
		return nil, classifyQBError("获取文件列表", err)
	}

	respText := string(body)
	if strings.Contains(respText, "Not Found") {
		slog.Warn("[qBittorrent] 找不到种子", "hash", hash)
		return nil, nil
	}

	slog.Debug("[qBittorrent] 获取种子文件列表响应", "hash", hash, "response", respText)
	var files []model.QBTorrentFile
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("解析文件列表失败: %w", err)
	}

	fileNames := make([]string, 0, len(files))
	for _, file := range files {
		fileNames = append(fileNames, file.Name)
	}
	return fileNames, nil
}

// GetTorrentInfo 获取单个种子详细信息
// 成功时返回 TorrentDownloadInfo, 失败返回 nil
func (d *QBittorrentDownloader) GetTorrentInfo(ctx context.Context, hash string) (*model.TorrentDownloadInfo, error) {
	var props model.QBTorrentProperties
	if err := d.client.GetJSON(ctx, d.endpoint(qbAPIProperties, url.Values{"hash": {hash}}), &props); err != nil {
		// 404 表示种子不存在但连接正常
		if apperrors.GetStatusCode(err) == http.StatusNotFound {
			slog.Warn("[qBittorrent] 种子不存在", "hash", hash)
			return nil, &apperrors.DownloadKeyError{Err: fmt.Errorf("种子不存在"), Key: hash}
		}
		if apperrors.IsParseError(err) {
			return nil, fmt.Errorf("解析种子信息失败: %w", err)
		}
		if apperrors.IsNetworkError(err) && apperrors.GetStatusCode(err) == 0 {
			slog.Error("[qBittorrent] torrent_info 连接错误", "error", err)
		}
		return nil, classifyQBError("获取种子信息", err)
	}

	slog.Debug("[qBittorrent] 种子信息", "hash", hash, "eta", props.Eta, "save_path", props.SavePath, "completion_date", props.CompletionDate)

	// 处理 completion_date
	completionDate := 0
	if props.CompletionDate != -1 {
		completionDate = int(props.CompletionDate)
	}

	return &model.TorrentDownloadInfo{
		ETA:       int(props.Eta),
		SavePath:  props.SavePath,
		Completed: completionDate,
	}, nil
}

// TorrentsInfo 获取种子信息列表
func (d *QBittorrentDownloader) TorrentsInfo(ctx context.Context, statusFilter, category string, tag *string, limit int) ([]map[string]any, error) {
	query := url.Values{
		"filter":   {statusFilter},
		"category": {category},
		"sort":     {"completion_on"},
		"reverse":  {"true"},
	}
	if tag != nil {
		query.Set("tag", *tag)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}

	var result []map[string]any
	if err := d.client.GetJSON(ctx, d.endpoint(qbAPIInfo, query), &result); err != nil {
		if apperrors.IsParseError(err) {
			return nil, fmt.Errorf("解析种子列表失败: %w", err)
		}
		return nil, classifyQBError("获取种子列表", err)
	}
	return result, nil
}

// CheckHash 检查种子是否存在，返回真实的 hash
func (d *QBittorrentDownloader) CheckHash(ctx context.Context, hash string) (string, error) {
	info, err := d.GetTorrentInfo(ctx, hash)
	if info != nil {
		return hash, nil
	}
	return hash, err
}

// Add 添加种子
func (d *QBittorrentDownloader) Add(ctx context.Context, torrentInfo *model.TorrentInfo, savePath string) ([]string, error) {
	// 准备基础表单数据
	data := map[string]string{
		"savepath": savePath,
		"category": "GotoBangumi",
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
		return nil, classifyQBError("添加种子", err)
	}

	respText := strings.ToLower(string(body))
	if strings.Contains(respText, "fail") {
		slog.Debug("[qBittorrent] 添加种子失败, 种子重复", "savepath", savePath, "response", respText)
		return nil, fmt.Errorf("[qBittorrent] 添加种子失败: %s", respText)
	}

	return extractHashes(torrentInfo), nil
}

// Delete 删除种子
func (d *QBittorrentDownloader) Delete(ctx context.Context, hashes []string) error {
	_, err := d.client.PostForm(ctx, d.endpoint(qbAPIDelete, nil), map[string]string{
		"hashes":      strings.Join(hashes, "|"),
		"deleteFiles": "true",
	})
	return classifyQBError("删除种子", err)
}

// Rename 重命名种子文件
func (d *QBittorrentDownloader) Rename(ctx context.Context, torrentHash, oldPath, newPath string) error {
	_, err := d.client.PostForm(ctx, d.endpoint(qbAPIRenameFile, nil), map[string]string{
		"hash":    torrentHash,
		"oldPath": oldPath,
		"newPath": newPath,
	})
	if err != nil {
		// 409 表示文件已存在
		if apperrors.GetStatusCode(err) == http.StatusConflict {
			slog.Error("[qBittorrent] 重命名错误，文件已存在", "oldPath", oldPath, "newPath", newPath)
			return fmt.Errorf("文件已存在")
		}
		return classifyQBError("重命名", err)
	}
	return nil
}

// Move 移动种子到新位置
func (d *QBittorrentDownloader) Move(ctx context.Context, hashes []string, newLocation string) error {
	_, err := d.client.PostForm(ctx, d.endpoint(qbAPISetLocation, nil), map[string]string{
		"hashes":   strings.Join(hashes, "|"),
		"location": newLocation,
	})
	return classifyQBError("移动种子", err)
}
