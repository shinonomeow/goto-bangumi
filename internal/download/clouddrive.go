package download

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	clouddrive "goto-bangumi/gen"
	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
)

/*
基于 115open 实测结论（详见 docs/02-clouddrive2-api.md）：
1: 登陆功能使用 api token，用来简化登陆认证；通过 FindFileByPath 返回的内嵌 CloudAPI 即可拿到 cloudName 和 userName(cloudAccountId)，不强依赖 GetAllCloudApis 权限
2: 离线下载（AddOfflineFiles）只能接收磁力，直接支持 Hybrid(V1+V2) 与纯 V1 磁力；ResultFilePaths 为空；重复添加报 code 10008，非法链接报 code 10004；批量换行拼接会静默吞错，应逐条提交
3: check 通过 ListAllOfflineFiles 按 infoHash 查找，1s 内即可查到
4: 检查下载进度使用 ListAllOfflineFiles（1-based 分页遍历，跨目录无遗漏且不截断），必须以 status == OFFLINE_FINISHED 判完成（不能看 percendDone == 100）；落盘文件用 GetSubFiles(ForceRefresh: true) 配合 OfflineFile.FileId == CloudDriveFile.Id 定位
5: 删除任务调用 RemoveOfflineFiles；是否连带删除文件由 DeleteFiles 控制
6: 重命名（RenameFile）传完整路径与新文件名，同名冲突报 AlreadyExists 且自动更新缓存；移动（MoveFile）原生支持 ConflictPolicy（Overwrite/Rename/Skip），具体覆盖策略可由上层决定
7: api limit 可选从 GetCloudAPIConfig 拿到 maxQueriesPerSecond，无 Get Cloud APIs 权限时回退默认限速
8: 获取离线列表已改用 ListAllOfflineFiles 按 pageCount 分页获取，参数从 FindFileByPath 的 CloudAPI 获取
9: CreateFolder 服务端原生支持递归多级创建且幂等（mkdir -p）；Add 高频调用采用乐观模式（遇 NotFound 再补建重试），Move 低频调用直接先 ensureFolder 确保目标目录存在
*/

const (
	cloudDriveDefaultQPS           = 2.0
	cloudDriveCheckFolderAfterSecs = 5
	cloudDriveMaxOfflinePages      = 2
)

// CloudDriveDownloader implements BaseDownloader using CloudDrive2 gRPC API.
// It maps torrent offline downloads onto the standard downloader interface:
//   - "hash"     = torrent info hash (same meaning as qBittorrent)
//   - "savePath" = CloudDrive2 virtual path, e.g. /115open/Downloads
//
// CloudDrive2 endpoint is the gRPC address, default port 19798.
type CloudDriveDownloader struct {
	conn        *grpc.ClientConn
	rpc         clouddrive.CloudDriveFileSrvClient
	config      *model.DownloaderConfig
	mu          sync.RWMutex
	token       string
	savePath    string
	cloudName   string
	cloudAcctID string
	limiter     *rate.Limiter
	// taskFolders 记录本次运行通过 Add 提交的 hash -> 实际目标目录，便于 GetTorrentFiles / GetTorrentInfo 定位
	taskFolders map[string]string
}

func NewCloudDriveDownloader() *CloudDriveDownloader {
	return &CloudDriveDownloader{
		limiter:     rate.NewLimiter(rate.Limit(cloudDriveDefaultQPS), 1),
		taskFolders: make(map[string]string),
	}
}

// Init creates the gRPC connection and stores the API token.
func (d *CloudDriveDownloader) Init(config *model.DownloaderConfig) error {
	if config == nil {
		return fmt.Errorf("config cannot be nil")
	}

	var cred grpc.DialOption
	// WARN: 并不支持使用 ssl 的连接，不知道哪里弄错了，还是用本地的吧
	if config.Ssl {
		cred = grpc.WithTransportCredentials(credentials.NewTLS(nil))
	} else {
		cred = grpc.WithTransportCredentials(insecure.NewCredentials())
	}

	conn, err := grpc.NewClient(config.Host, cred)
	if err != nil {
		return fmt.Errorf("CloudDrive2 connect to %s: %w", config.Host, err)
	}

	d.mu.Lock()
	oldConn := d.conn
	d.config = config
	d.token = strings.TrimSpace(config.Token)
	d.savePath = cleanCloudPath(config.SavePath)
	d.cloudName = ""
	d.cloudAcctID = ""
	if d.limiter == nil {
		d.limiter = rate.NewLimiter(rate.Limit(cloudDriveDefaultQPS), 1)
	}
	if d.taskFolders == nil {
		d.taskFolders = make(map[string]string)
	}
	d.conn = conn
	d.rpc = clouddrive.NewCloudDriveFileSrvClient(conn)
	d.mu.Unlock()

	if oldConn != nil {
		_ = oldConn.Close()
	}
	return nil
}

func (d *CloudDriveDownloader) wait(ctx context.Context) error {
	d.mu.RLock()
	l := d.limiter
	d.mu.RUnlock()
	if l == nil {
		return nil
	}
	if err := l.Wait(ctx); err != nil {
		slog.Debug("[CloudDrive2] request interrupted by user", "error", err)
		return err
	}
	return nil
}

// authCtx attaches the stored API token to outgoing gRPC metadata.
func (d *CloudDriveDownloader) authCtx(ctx context.Context) context.Context {
	d.mu.RLock()
	token := d.token
	d.mu.RUnlock()
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
}

func (d *CloudDriveDownloader) getSavePath() string {
	d.mu.RLock()
	p := d.savePath
	d.mu.RUnlock()
	return p
}

// cleanCloudPath 规范化 CloudDrive2 虚拟路径（统一 POSIX 斜杠、补前导 /、去末尾 /）。
func cleanCloudPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

// resolvePath 将入参路径解析为 CloudDrive2 完整虚拟路径：
//   - 空路径回退为配置的 SavePath
//   - 已是 "/" 开头的绝对路径直接规范化
//   - 相对路径拼接到 SavePath 下
func (d *CloudDriveDownloader) resolvePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return d.getSavePath()
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	base := d.getSavePath()
	if base == "" {
		return cleanCloudPath(p)
	}
	return path.Join(base, p)
}

// Check verifies the API token, ensures SavePath exists and supports offline download,
// resolves the cloud account via FindFileByPath (without requiring Get Cloud APIs),
// and optionally loads the QPS limit via GetCloudAPIConfig. Called once at startup.
func (d *CloudDriveDownloader) Check(ctx context.Context) error {
	d.mu.RLock()
	token := d.token
	savePath := d.savePath
	d.mu.RUnlock()

	if token == "" {
		return fmt.Errorf("[CloudDrive2] API token 为空，请配置 token")
	}
	if savePath == "" {
		return fmt.Errorf("[CloudDrive2] SavePath 为空，请配置下载路径")
	}

	// 优先通过 FindFileByPath 校验 SavePath 并直接提取内嵌 CloudAPI（不强依赖 Get Cloud APIs 权限）
	f, err := d.findOrCreateSavePath(ctx, savePath)
	if err != nil {
		return err
	}
	if !f.GetIsDirectory() {
		return fmt.Errorf("[CloudDrive2] SavePath 不是目录: %s", savePath)
	}
	if f.GetReadOnly() {
		return fmt.Errorf("[CloudDrive2] SavePath 所在云盘为只读: %s", f.GetFullPathName())
	}
	if !f.GetCanOfflineDownload() {
		return fmt.Errorf("[CloudDrive2] SavePath 不支持离线下载: %s", f.GetFullPathName())
	}

	canonicalPath := cleanCloudPath(f.GetFullPathName())
	if canonicalPath == "" {
		canonicalPath = savePath
	}

	var cloudName, userName string
	if ca := f.GetCloudAPI(); ca != nil {
		cloudName = ca.GetName()
		userName = ca.GetUserName()
	}

	// 兜底：若内嵌 CloudAPI 缺失，尝试 GetAllCloudApis 匹配云盘
	if cloudName == "" || userName == "" {
		cName, uName, apiErr := d.resolveCloudFromAllApis(ctx, canonicalPath)
		if apiErr != nil {
			return apiErr
		}
		cloudName, userName = cName, uName
	}

	// 可选：尝试通过 GetCloudAPIConfig 拿到 maxQueriesPerSecond（无 Get Cloud APIs 权限时保留默认限速）
	var qps float64
	if err := d.wait(ctx); err != nil {
		return err
	}
	cfg, err := d.rpc.GetCloudAPIConfig(d.authCtx(ctx), &clouddrive.GetCloudAPIConfigRequest{
		CloudName: cloudName,
		UserName:  userName,
	})
	if err != nil {
		slog.Debug("[CloudDrive2] could not fetch cloud API config, using default QPS",
			"cloudName", cloudName, "userName", userName, "defaultQPS", cloudDriveDefaultQPS, "error", err)
	} else {
		qps = cfg.GetMaxQueriesPerSecond()
	}

	d.mu.Lock()
	d.savePath = canonicalPath
	d.cloudName = cloudName
	d.cloudAcctID = userName
	if qps > 0 {
		d.limiter = rate.NewLimiter(rate.Limit(qps), 1)
	}
	d.mu.Unlock()

	slog.Debug("[CloudDrive2] resolved cloud",
		"path", canonicalPath, "name", cloudName, "accountId", userName, "qps", qps)
	return nil
}

// findOrCreateSavePath 查找 SavePath；若返回 NotFound 且位于云盘根下，则通过 CreateFolder 自动创建后再查。
func (d *CloudDriveDownloader) findOrCreateSavePath(ctx context.Context, savePath string) (*clouddrive.CloudDriveFile, error) {
	f, err := d.findFileByPath(ctx, savePath)
	if err == nil {
		return f, nil
	}
	if status.Code(err) != codes.NotFound {
		return nil, rpcError(ctx, "CloudDrive2 FindFileByPath", err)
	}
	if err := d.ensureFolder(ctx, savePath); err != nil {
		return nil, fmt.Errorf("[CloudDrive2] create SavePath %s failed: %w", savePath, err)
	}
	f, err = d.findFileByPath(ctx, savePath)
	if err != nil {
		return nil, rpcError(ctx, "CloudDrive2 FindFileByPath", err)
	}
	return f, nil
}

func (d *CloudDriveDownloader) resolveCloudFromAllApis(ctx context.Context, targetFullPath string) (string, string, error) {
	if err := d.wait(ctx); err != nil {
		return "", "", err
	}
	apis, err := d.rpc.GetAllCloudApis(d.authCtx(ctx), &emptypb.Empty{})
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.PermissionDenied {
			return "", "", fmt.Errorf("[CloudDrive2] get cloud APIs permission denied, please allow <Get Cloud APIs>: %w", err)
		}
		return "", "", rpcError(ctx, "CloudDrive2 GetAllCloudApis", err)
	}
	if len(apis.GetApis()) == 0 {
		return "", "", fmt.Errorf("[CloudDrive2] no cloud account found")
	}

	// 从 SavePath 的第一个路径段提取云盘名称，匹配 API 列表来确定使用哪个云盘账号
	targetPath := cloudPathFromPath(targetFullPath)
	selected := apis.GetApis()[0]
	for _, api := range apis.GetApis() {
		if strings.EqualFold(api.GetPath(), targetPath) {
			selected = api
			break
		}
	}
	return selected.GetName(), selected.GetUserName(), nil
}

// ensureAccountInfo 确保 cloudName 和 cloudAcctID 已就绪（避免启动时异步 Check 尚未完成导致调用失败）。
func (d *CloudDriveDownloader) ensureAccountInfo(ctx context.Context) (string, string, error) {
	d.mu.RLock()
	cloudName := d.cloudName
	cloudAcctID := d.cloudAcctID
	savePath := d.savePath
	d.mu.RUnlock()
	if cloudName != "" && cloudAcctID != "" {
		return cloudName, cloudAcctID, nil
	}
	if savePath == "" {
		return "", "", fmt.Errorf("[CloudDrive2] cloud account info not available: SavePath is empty")
	}

	f, err := d.findFileByPath(ctx, savePath)
	if err != nil {
		return "", "", rpcError(ctx, "CloudDrive2 FindFileByPath", err)
	}
	ca := f.GetCloudAPI()
	if ca == nil || ca.GetName() == "" || ca.GetUserName() == "" {
		cName, uName, apiErr := d.resolveCloudFromAllApis(ctx, savePath)
		if apiErr != nil {
			return "", "", apiErr
		}
		cloudName, cloudAcctID = cName, uName
	} else {
		cloudName = ca.GetName()
		cloudAcctID = ca.GetUserName()
	}

	d.mu.Lock()
	d.cloudName = cloudName
	d.cloudAcctID = cloudAcctID
	if full := cleanCloudPath(f.GetFullPathName()); full != "" {
		d.savePath = full
	}
	d.mu.Unlock()
	return cloudName, cloudAcctID, nil
}

// cloudPathFromPath extracts the first path segment: "/115open/dir" -> "/115open".
func cloudPathFromPath(p string) string {
	p = cleanCloudPath(p)
	if p == "" || p == "/" {
		return ""
	}
	if idx := strings.IndexByte(p[1:], '/'); idx >= 0 {
		return p[:idx+1]
	}
	return p
}

// findFileByPath 查询路径对应的 CloudDriveFile（路径不存在时保留原始 NotFound 错误供上层判断）。
func (d *CloudDriveDownloader) findFileByPath(ctx context.Context, fullPath string) (*clouddrive.CloudDriveFile, error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	return d.rpc.FindFileByPath(d.authCtx(ctx), &clouddrive.FindFileByPathRequest{
		Path: fullPath,
	})
}

// ensureFolder 利用 CloudDrive2 的 CreateFolder 原生递归幂等特性（mkdir -p）确保目标目录存在。
func (d *CloudDriveDownloader) ensureFolder(ctx context.Context, fullPath string) error {
	fullPath = cleanCloudPath(fullPath)
	if fullPath == "" || fullPath == "/" {
		return fmt.Errorf("[CloudDrive2] invalid folder path: %q", fullPath)
	}
	parent := path.Dir(fullPath)
	name := path.Base(fullPath)
	// 云盘根路径（如 /115open）本身不能用 CreateFolder 创建
	if parent == "/" {
		return nil
	}

	if err := d.wait(ctx); err != nil {
		return err
	}
	res, err := d.rpc.CreateFolder(d.authCtx(ctx), &clouddrive.CreateFolderRequest{
		ParentPath: parent,
		FolderName: name,
	})
	if err != nil {
		return rpcError(ctx, "CloudDrive2 CreateFolder", err)
	}
	if !res.GetResult().GetSuccess() {
		return fmt.Errorf("[CloudDrive2] create folder %s failed: %s", fullPath, res.GetResult().GetErrorMessage())
	}
	return nil
}

// Add submits a magnet URI to CloudDrive2 offline download queue.
// Returns the info hashes already known from TorrentInfo since CloudDrive2
// returns empty ResultFilePaths in the AddOfflineFiles response.
// 1. 乐观模式：先直接提交 AddOfflineFiles，仅当返回 codes.NotFound（目标目录不存在）时调用 CreateFolder（原生递归幂等）补建并重试一次
// 2. 逐条提交磁力（Hybrid V1+V2 与纯 V1 均直接支持），并传 CheckFolderAfterSecs 自动刷新目标目录缓存
// 3. 记录 hash -> targetFolder，供后续 GetTorrentFiles / GetTorrentInfo 定位
func (d *CloudDriveDownloader) Add(ctx context.Context, torrentInfo *model.TorrentInfo, savePath string) ([]string, error) {
	if torrentInfo == nil {
		return nil, fmt.Errorf("[CloudDrive2] torrentInfo cannot be nil")
	}
	magnetURL := strings.TrimSpace(torrentInfo.MagnetURI)
	if magnetURL == "" && torrentInfo.InfoHashV1 != "" {
		magnetURL = "magnet:?xt=urn:btih:" + torrentInfo.InfoHashV1
	}
	if magnetURL == "" {
		return nil, fmt.Errorf("[CloudDrive2] magnet URI required for offline download")
	}

	targetFolder := d.resolvePath(savePath)
	if targetFolder == "" {
		return nil, fmt.Errorf("[CloudDrive2] target folder is empty")
	}

	req := &clouddrive.AddOfflineFileRequest{
		Urls:                 magnetURL,
		ToFolder:             targetFolder,
		CheckFolderAfterSecs: proto.Uint64(cloudDriveCheckFolderAfterSecs),
	}

	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	result, err := d.rpc.AddOfflineFiles(d.authCtx(ctx), req)
	if err != nil && status.Code(err) == codes.NotFound {
		// 目标目录不存在，补建后重试一次
		if mkErr := d.ensureFolder(ctx, targetFolder); mkErr != nil {
			return nil, mkErr
		}
		if err := d.wait(ctx); err != nil {
			return nil, err
		}
		result, err = d.rpc.AddOfflineFiles(d.authCtx(ctx), req)
	}
	if err != nil {
		return nil, rpcError(ctx, "CloudDrive2 AddOfflineFiles", err)
	}
	if !result.GetSuccess() {
		return nil, fmt.Errorf("[CloudDrive2] add offline failed: %s", result.GetErrorMessage())
	}

	hashes := extractHashes(torrentInfo)
	d.mu.Lock()
	for _, h := range hashes {
		d.taskFolders[strings.ToLower(h)] = targetFolder
	}
	d.mu.Unlock()

	return hashes, nil
}

func (d *CloudDriveDownloader) taskFolderFor(hash string) string {
	d.mu.RLock()
	folder := d.taskFolders[strings.ToLower(hash)]
	fallback := d.savePath
	d.mu.RUnlock()
	if folder != "" {
		return folder
	}
	return fallback
}

// listOfflineFiles 使用 ListAllOfflineFiles（1-based 分页）拉取离线任务列表，
// 避免 ListOfflineFilesByPath 仅查单层目录或单页截断的问题。limit <= 0 表示拉取全部页。
func (d *CloudDriveDownloader) listOfflineFiles(ctx context.Context, limit int) ([]*clouddrive.OfflineFile, error) {
	cloudName, cloudAcctID, err := d.ensureAccountInfo(ctx)
	if err != nil {
		return nil, err
	}

	var all []*clouddrive.OfflineFile
	for page := uint32(1); ; page++ {
		if err := d.wait(ctx); err != nil {
			return nil, err
		}
		res, err := d.rpc.ListAllOfflineFiles(d.authCtx(ctx), &clouddrive.OfflineFileListAllRequest{
			CloudName:      cloudName,
			CloudAccountId: cloudAcctID,
			Page:           page,
		})
		if err != nil {
			return nil, rpcError(ctx, "CloudDrive2 ListAllOfflineFiles", err)
		}
		files := res.GetOfflineFiles()
		all = append(all, files...)
		if limit > 0 && len(all) >= limit {
			return all[:limit], nil
		}
		if len(files) == 0 || page >= res.GetPageCount() {
			break
		}
	}
	return all, nil
}

// findOfflineFile 通过 ListAllOfflineFiles 逐页查找指定 info hash（大小写不敏感），
// 命中即提前返回，最多查询前 cloudDriveMaxOfflinePages 页（默认 2 页）以避免历史任务过多时无效翻页。
func (d *CloudDriveDownloader) findOfflineFile(ctx context.Context, hash string) (*clouddrive.OfflineFile, error) {
	cloudName, cloudAcctID, err := d.ensureAccountInfo(ctx)
	if err != nil {
		return nil, err
	}

	for page := uint32(1); page <= cloudDriveMaxOfflinePages; page++ {
		if err := d.wait(ctx); err != nil {
			return nil, err
		}
		res, err := d.rpc.ListAllOfflineFiles(d.authCtx(ctx), &clouddrive.OfflineFileListAllRequest{
			CloudName:      cloudName,
			CloudAccountId: cloudAcctID,
			Page:           page,
		})
		if err != nil {
			return nil, rpcError(ctx, "CloudDrive2 ListAllOfflineFiles", err)
		}
		files := res.GetOfflineFiles()
		for _, f := range files {
			if strings.EqualFold(f.GetInfoHash(), hash) {
				return f, nil
			}
		}
		if len(files) == 0 || page >= res.GetPageCount() {
			break
		}
	}

	return nil, &apperrors.DownloadKeyError{
		Err: fmt.Errorf("offline task not found"),
		Key: hash,
	}
}

// GetTorrentInfo looks up an offline download task by its info hash.
// 实测中 115open 会出现 status=OFFLINE_DOWNLOADING 但 percendDone=100.0% 的中间态，
// 因此严格以 OFFLINE_FINISHED 判断完成，OFFLINE_ERROR 返回明确错误。
func (d *CloudDriveDownloader) GetTorrentInfo(ctx context.Context, hash string) (*model.TorrentDownloadInfo, error) {
	f, err := d.findOfflineFile(ctx, hash)
	if err != nil {
		return nil, err
	}

	info := &model.TorrentDownloadInfo{
		SavePath: d.taskFolderFor(hash),
		ETA:      -1,
	}
	switch f.GetStatus() {
	case clouddrive.OfflineFileStatus_OFFLINE_FINISHED:
		info.ETA = 0
		info.Completed = int(time.Now().Unix())
	case clouddrive.OfflineFileStatus_OFFLINE_ERROR:
		return nil, fmt.Errorf("[CloudDrive2] offline task failed: hash=%s name=%s", hash, f.GetName())
	}
	return info, nil
}

// GetTorrentFiles lists downloaded files for the offline task identified by hash.
// 对于 115open，单文件种子也会强包一层同名目录，且 OfflineFile.FileId == CloudDriveFile.Id。
// 因目录缓存默认不过期（dirCacheTTL=0），统一使用 ForceRefresh: true 定位目录并递归收集文件，
// 返回 CloudDrive2 完整虚拟路径，可直接传给 Rename / Move。
func (d *CloudDriveDownloader) GetTorrentFiles(ctx context.Context, hash string) ([]string, error) {
	f, err := d.findOfflineFile(ctx, hash)
	if err != nil {
		return nil, err
	}

	baseFolder := d.taskFolderFor(hash)
	if baseFolder == "" {
		return nil, fmt.Errorf("[CloudDrive2] save folder unknown for hash %s", hash)
	}

	entries, err := d.listSubFiles(ctx, baseFolder, true)
	if err != nil {
		return nil, err
	}

	// 优先用 OfflineFile.FileId 精确匹配，其次回退按 Name 匹配
	var target *clouddrive.CloudDriveFile
	fileID := f.GetFileId()
	taskName := f.GetName()
	for _, entry := range entries {
		if fileID != "" && entry.GetId() == fileID {
			target = entry
			break
		}
		if target == nil && taskName != "" && entry.GetName() == taskName {
			target = entry
		}
	}
	if target == nil {
		slog.Debug("[CloudDrive2] GetTorrentFiles: downloaded entry not visible yet",
			"folder", baseFolder, "name", taskName, "fileId", fileID)
		return nil, nil
	}

	if !target.GetIsDirectory() {
		return []string{target.GetFullPathName()}, nil
	}
	return d.collectFiles(ctx, target.GetFullPathName())
}

// collectFiles 递归列出目录下的所有非目录文件（返回完整虚拟路径）。
func (d *CloudDriveDownloader) collectFiles(ctx context.Context, dirPath string) ([]string, error) {
	subs, err := d.listSubFiles(ctx, dirPath, true)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(subs))
	for _, sub := range subs {
		if sub.GetIsDirectory() {
			nested, err := d.collectFiles(ctx, sub.GetFullPathName())
			if err != nil {
				return nil, err
			}
			files = append(files, nested...)
			continue
		}
		files = append(files, sub.GetFullPathName())
	}
	return files, nil
}

// listSubFiles collects all file entries from the streaming GetSubFiles RPC.
func (d *CloudDriveDownloader) listSubFiles(ctx context.Context, dirPath string, forceRefresh bool) ([]*clouddrive.CloudDriveFile, error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}

	stream, err := d.rpc.GetSubFiles(d.authCtx(ctx), &clouddrive.ListSubFileRequest{
		Path:         dirPath,
		ForceRefresh: forceRefresh,
	})
	if err != nil {
		return nil, rpcError(ctx, "CloudDrive2 GetSubFiles", err)
	}

	var all []*clouddrive.CloudDriveFile
	for {
		reply, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, rpcError(ctx, "CloudDrive2 GetSubFiles", err)
		}
		all = append(all, reply.GetSubFiles()...)
	}
	return all, nil
}

// TorrentsInfo returns all offline download tasks as generic maps.
// statusFilter, category, tag are accepted for interface compatibility
// but CloudDrive2 does not support server-side filtering on offline tasks.
func (d *CloudDriveDownloader) TorrentsInfo(ctx context.Context, statusFilter, category string, tag *string, limit int) ([]map[string]any, error) {
	files, err := d.listOfflineFiles(ctx, limit)
	if err != nil {
		return nil, err
	}

	savePath := d.getSavePath()
	result := make([]map[string]any, 0, len(files))
	for _, f := range files {
		result = append(result, map[string]any{
			"hash":      f.GetInfoHash(),
			"name":      f.GetName(),
			"size":      f.GetSize(),
			"status":    f.GetStatus().String(),
			"progress":  f.GetPercendDone(),
			"file_id":   f.GetFileId(),
			"parent_id": f.GetParentId(),
			"save_path": savePath,
			"category":  "GotoBangumi",
		})
	}
	return result, nil
}

// CheckHash verifies an info hash exists in the offline download list.
func (d *CloudDriveDownloader) CheckHash(ctx context.Context, hash string) (string, error) {
	f, err := d.findOfflineFile(ctx, hash)
	if err != nil {
		return hash, err
	}
	return f.GetInfoHash(), nil
}

// Rename renames a file at oldPath to newPath on the CloudDrive2 filesystem.
// torrentHash is unused; oldPath supports full CloudDrive2 virtual paths or paths relative to SavePath.
// 传入的 newPath 可能是完整路径或纯文件名，这里提取文件名部分传给 RenameFile（RenameFile 会自动更新本地缓存）。
func (d *CloudDriveDownloader) Rename(ctx context.Context, torrentHash, oldPath, newPath string) error {
	fullOldPath := d.resolvePath(oldPath)
	newName := path.Base(strings.ReplaceAll(strings.TrimSpace(newPath), "\\", "/"))
	if newName == "" || newName == "." || newName == "/" {
		return fmt.Errorf("[CloudDrive2] invalid new filename: %q", newPath)
	}

	if err := d.wait(ctx); err != nil {
		return err
	}

	result, err := d.rpc.RenameFile(d.authCtx(ctx), &clouddrive.RenameFileRequest{
		TheFilePath: fullOldPath,
		NewName:     newName,
	})
	if err != nil {
		return rpcError(ctx, "CloudDrive2 RenameFile", err)
	}
	if !result.GetSuccess() {
		return fmt.Errorf("[CloudDrive2] rename failed: %s", result.GetErrorMessage())
	}
	return nil
}

// Move moves files (identified by their CloudDrive2 paths) to newLocation.
// 移动前先通过 CreateFolder 确保目标目录存在，避免 MoveFile 返回 NotFound。
func (d *CloudDriveDownloader) Move(ctx context.Context, hashes []string, newLocation string) error {
	return d.MoveWithPolicy(ctx, hashes, newLocation, nil)
}

// MoveWithPolicy moves files to newLocation with an optional ConflictPolicy (Overwrite / Rename / Skip).
func (d *CloudDriveDownloader) MoveWithPolicy(ctx context.Context, filePaths []string, newLocation string, policy *clouddrive.MoveFileRequest_ConflictPolicy) error {
	if len(filePaths) == 0 {
		return nil
	}
	destPath := d.resolvePath(newLocation)
	if err := d.ensureFolder(ctx, destPath); err != nil {
		return err
	}

	resolved := make([]string, 0, len(filePaths))
	for _, p := range filePaths {
		resolved = append(resolved, d.resolvePath(p))
	}

	if err := d.wait(ctx); err != nil {
		return err
	}
	result, err := d.rpc.MoveFile(d.authCtx(ctx), &clouddrive.MoveFileRequest{
		TheFilePaths:   resolved,
		DestPath:       destPath,
		ConflictPolicy: policy,
	})
	if err != nil {
		return rpcError(ctx, "CloudDrive2 MoveFile", err)
	}
	if !result.GetSuccess() {
		return fmt.Errorf("[CloudDrive2] move failed: %s", result.GetErrorMessage())
	}
	return nil
}

// Delete removes offline download tasks by their info hashes.
func (d *CloudDriveDownloader) Delete(ctx context.Context, hashes []string) error {
	// 只是无法删除文件，到也是小问题
	cloudName, cloudAcctID, err := d.ensureAccountInfo(ctx)
	if err != nil {
		return err
	}

	if err := d.wait(ctx); err != nil {
		return err
	}

	result, err := d.rpc.RemoveOfflineFiles(d.authCtx(ctx), &clouddrive.RemoveOfflineFilesRequest{
		CloudName:      cloudName,
		CloudAccountId: cloudAcctID,
		InfoHashes:     hashes,
		DeleteFiles:    true,
	})
	if err != nil {
		return rpcError(ctx, "CloudDrive2 RemoveOfflineFiles", err)
	}
	if !result.GetSuccess() {
		return fmt.Errorf("[CloudDrive2] delete failed: %s", result.GetErrorMessage())
	}

	d.mu.Lock()
	for _, h := range hashes {
		delete(d.taskFolders, strings.ToLower(h))
	}
	d.mu.Unlock()
	return nil
}

// GetDownloadURL returns the HTTP download URL for a file at path.
// The caller is responsible for making the HTTP request with the returned headers.
func (d *CloudDriveDownloader) GetDownloadURL(ctx context.Context, filePath string, preview bool) (string, map[string]string, error) {
	if err := d.wait(ctx); err != nil {
		return "", nil, err
	}

	info, err := d.rpc.GetDownloadUrlPath(d.authCtx(ctx), &clouddrive.GetDownloadUrlPathRequest{
		Path:         d.resolvePath(filePath),
		Preview:      preview,
		GetDirectUrl: true,
	})
	if err != nil {
		return "", nil, rpcError(ctx, "CloudDrive2 GetDownloadUrlPath", err)
	}

	// Prefer direct URL from cloud storage provider
	if directURL := info.GetDirectUrl(); directURL != "" {
		headers := info.GetAdditionalHeaders()
		if ua := info.GetUserAgent(); ua != "" {
			if headers == nil {
				headers = make(map[string]string)
			}
			headers["User-Agent"] = ua
		}
		return directURL, headers, nil
	}

	// Assemble URL from template: replace {SCHEME}, {HOST}, {PREVIEW}
	scheme := "http"
	if d.config.Ssl {
		scheme = "https"
	}
	host := d.config.Host
	previewStr := "false"
	if preview {
		previewStr = "true"
	}

	urlPath := info.GetDownloadUrlPath()
	urlPath = strings.ReplaceAll(urlPath, "{SCHEME}", scheme)
	urlPath = strings.ReplaceAll(urlPath, "{HOST}", host)
	urlPath = strings.ReplaceAll(urlPath, "{PREVIEW}", previewStr)

	assembledURL := scheme + "://" + host + urlPath
	return assembledURL, nil, nil
}
