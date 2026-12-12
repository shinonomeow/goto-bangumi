package download

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/download/clouddrivepb"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

/*
基于 115open 实测结论（详见 docs/02-clouddrive2-api.md）：
1: 登陆功能使用 api token，用来简化登陆认证；通过 FindFileByPath 返回的内嵌 CloudAPI 即可拿到 cloudName 和 userName(cloudAccountId)，不强依赖 GetAllCloudApis 权限
2: 离线下载（AddOfflineFiles）只能接收磁力，直接支持 Hybrid(V1+V2) 与纯 V1 磁力；ResultFilePaths 为空；重复添加报 code 10008，非法链接报 code 10004；批量换行拼接会静默吞错，应逐条提交
3: 列表查询（ListTorrents）通过 ListAllOfflineFiles（1-based 分页，最多拉前 cloudDriveMaxOfflinePages 页，跨目录无遗漏）直接返回状态列表，不做单 hash 检查，由上层统一匹配
4: 进度状态必须以 status == OFFLINE_FINISHED 判完成（不能看 percendDone == 100），OFFLINE_ERROR 判失败；落盘文件按 TorrentRef.SavePath 用 GetSubFiles(ForceRefresh: true) 配合 ListTorrents 缓存的 OfflineFile.FileId == CloudDriveFile.Id 定位（无内存目录依赖，重启可恢复）
5: 删除任务调用 RemoveOfflineFiles；是否连带删除文件由 DeleteFiles 控制
6: 重命名（RenameFiles）以 TorrentRef.SavePath 作为目标季目录，按三阶段批处理与 qBittorrent 语义对齐：逐个 RenameFile 原地改名 -> 一次 MoveFile 批量拍平外壳子目录到目标季目录 -> GetFileDetailProperties 确认无残留文件后 DeleteFile 清理最外层空外壳；已在目标目录且同名的项直接跳过
7: api limit 可选从 GetCloudAPIConfig 拿到 maxQueriesPerSecond，无 Get Cloud APIs 权限时回退默认限速；通过 gRPC WithDefaultServiceConfig 统一控制单次 RPC 超时（cloudDriveRPCTimeout），通过 client interceptor 统一处理限速与 Bearer token 认证
8: 获取离线列表已改用 ListAllOfflineFiles 按 pageCount 分页获取，参数从 FindFileByPath 的 CloudAPI 获取
9: CreateFolder 服务端原生支持递归多级创建且幂等（mkdir -p）；Add 高频调用采用乐观模式（遇 NotFound 再补建重试），Move 低频调用直接先 ensureFolder 确保目标目录存在
*/

const (
	cloudDriveDefaultQPS           = 2.0
	cloudDriveCheckFolderAfterSecs = 5
	cloudDriveMaxOfflinePages      = 2
	cloudDriveRPCTimeout           = 30 * time.Second
)

var _ BaseDownloader = (*CloudDriveDownloader)(nil)

// cloudDriveOfflineMeta 缓存 ListTorrents 返回的离线任务元信息，供 ListFiles 定位落盘目录时复用。
type cloudDriveOfflineMeta struct {
	fileID string
	name   string
}

// CloudDriveDownloader implements BaseDownloader using CloudDrive2 gRPC API.
// It maps torrent offline downloads onto the standard downloader interface:
//   - "hash"     = torrent info hash (same meaning as qBittorrent)
//   - "savePath" = CloudDrive2 virtual path, e.g. /115open/Downloads
//
// CloudDrive2 endpoint is the gRPC address, default port 19798.
type CloudDriveDownloader struct {
	conn        *grpc.ClientConn
	rpc         clouddrivepb.CloudDriveFileSrvClient
	config      *conf.DownloaderConfig
	token       string
	savePath    string
	cloudName   string
	cloudAcctID string
	limiter     *rate.Limiter
	rpcTimeout  time.Duration

	// mu 仅保护运行期动态缓存（offlineMeta）；
	// 连接、token、savePath、云盘账号与限速器在 Init + 启动期 Check 完成后保持只读。
	mu sync.RWMutex
	// offlineMeta 记录最近一次 ListTorrents 拿到的 hash -> (fileID, name)，减少 ListFiles 重复查列表（未命中时自动回退查接口）
	offlineMeta map[string]cloudDriveOfflineMeta
}

func NewCloudDriveDownloader() *CloudDriveDownloader {
	return &CloudDriveDownloader{
		limiter:     rate.NewLimiter(rate.Limit(cloudDriveDefaultQPS), 1),
		rpcTimeout:  cloudDriveRPCTimeout,
		offlineMeta: make(map[string]cloudDriveOfflineMeta),
	}
}

// Init creates the gRPC connection (with default per-RPC timeout, rate-limit and Bearer auth interceptors)
// and stores the API token.
func (d *CloudDriveDownloader) Init(config *conf.DownloaderConfig) error {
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

	conn, err := grpc.NewClient(config.Host, d.dialOptions(cred)...)
	if err != nil {
		return fmt.Errorf("CloudDrive2 connect to %s: %w", config.Host, err)
	}

	oldConn := d.conn
	d.config = config
	d.token = strings.TrimSpace(config.Token)
	d.savePath = strings.TrimSpace(config.SavePath)
	if d.savePath != "" {
		d.savePath = path.Clean(d.savePath)
	}
	d.cloudName = ""
	d.cloudAcctID = ""
	d.limiter.SetLimit(rate.Limit(cloudDriveDefaultQPS))
	d.conn = conn
	d.rpc = clouddrivepb.NewCloudDriveFileSrvClient(conn)

	if oldConn != nil {
		_ = oldConn.Close()
	}
	return nil
}

// dialOptions 构造 gRPC 连接参数：
//   - 通过 DefaultServiceConfig 为整个 CloudDriveFileSrv 服务统一配置单次 RPC 超时（unary 与 streaming 均生效）
//   - 通过 Unary/Stream Interceptor 统一执行客户端限速与 Bearer token 注入（拦截器先于 serviceConfig 超时生效，限速排队不消耗单次超时）
func (d *CloudDriveDownloader) dialOptions(cred grpc.DialOption) []grpc.DialOption {
	serviceCfg := fmt.Sprintf(
		`{"methodConfig":[{"name":[{"service":"%s"}],"timeout":"%ss"}]}`,
		clouddrivepb.CloudDriveFileSrv_ServiceDesc.ServiceName,
		strconv.FormatFloat(d.rpcTimeout.Seconds(), 'f', -1, 64),
	)
	return []grpc.DialOption{
		cred,
		grpc.WithDefaultServiceConfig(serviceCfg),
		grpc.WithUnaryInterceptor(d.unaryInterceptor),
		grpc.WithStreamInterceptor(d.streamInterceptor),
	}
}

func (d *CloudDriveDownloader) unaryInterceptor(
	ctx context.Context,
	method string,
	req, reply any,
	cc *grpc.ClientConn,
	invoker grpc.UnaryInvoker,
	opts ...grpc.CallOption,
) error {
	if err := d.wait(ctx); err != nil {
		return err
	}
	rctx := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+d.token)
	return invoker(rctx, method, req, reply, cc, opts...)
}

func (d *CloudDriveDownloader) streamInterceptor(
	ctx context.Context,
	desc *grpc.StreamDesc,
	cc *grpc.ClientConn,
	method string,
	streamer grpc.Streamer,
	opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	rctx := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+d.token)
	return streamer(rctx, desc, cc, method, opts...)
}

// Close 关闭底层 gRPC 连接。
func (d *CloudDriveDownloader) Close() error {
	if d.conn != nil {
		return d.conn.Close()
	}
	return nil
}

func (d *CloudDriveDownloader) wait(ctx context.Context) error {
	if err := d.limiter.Wait(ctx); err != nil {
		slog.Debug("[CloudDrive2] request interrupted by user", "error", err)
		return err
	}
	return nil
}

// resolvePath 将入参路径解析为 CloudDrive2 完整虚拟路径：
//   - 空路径回退为配置的 SavePath
//   - 已是 "/" 开头的绝对路径直接规范化
//   - 相对路径拼接到 SavePath 下
func (d *CloudDriveDownloader) resolvePath(p string) string {
	if p == "" {
		return d.savePath
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return path.Join(d.savePath, p)
}

// Check verifies the API token, requires SavePath to already exist (never auto-creating it)
// and support offline download, resolves the cloud account via FindFileByPath
// (without requiring Get Cloud APIs), and optionally loads the QPS limit via GetCloudAPIConfig.
// 首次启动检查通过后会固化 savePath、cloudName、cloudAcctID 与限速器；
func (d *CloudDriveDownloader) Check(ctx context.Context) error {
	if d.token == "" {
		return fmt.Errorf("[CloudDrive2] API token 为空，请配置 token")
	}
	if d.savePath == "" {
		return fmt.Errorf("[CloudDrive2] SavePath 为空，请配置下载路径")
	}

	// 优先通过 FindFileByPath 校验 SavePath 已存在并直接提取内嵌 CloudAPI
	// 不自动创建 SavePath，要求用户预先创建目录以确认配置的是真正想要的目录（且不强依赖 Get Cloud APIs 权限）
	f, err := d.rpc.FindFileByPath(ctx, &clouddrivepb.FindFileByPathRequest{
		Path: d.savePath,
	})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return fmt.Errorf("[CloudDrive2] SavePath 不存在，请先手动创建目录: %s", d.savePath)
		}
		return classifyGRPC(ctx, "CloudDrive2 FindFileByPath", err)
	}
	if !f.GetIsDirectory() {
		return fmt.Errorf("[CloudDrive2] SavePath 不是目录: %s", d.savePath)
	}
	if f.GetReadOnly() {
		return fmt.Errorf("[CloudDrive2] SavePath 所在云盘为只读: %s", f.GetFullPathName())
	}
	if !f.GetCanOfflineDownload() {
		return fmt.Errorf("[CloudDrive2] SavePath 不支持离线下载: %s", f.GetFullPathName())
	}

	canonicalPath := f.GetFullPathName()

	ca := f.GetCloudAPI()
	if ca == nil || ca.GetName() == "" || ca.GetUserName() == "" {
		return fmt.Errorf("[CloudDrive2] SavePath 未返回云盘账号信息: %s", canonicalPath)
	}

	// 运行期间的重复 Check 只验证连通性与路径权限，不再改写已初始化字段，保证运行期只读安全
	if d.cloudName != "" && d.cloudAcctID != "" {
		return nil
	}

	cloudName, userName := ca.GetName(), ca.GetUserName()

	// 可选：尝试通过 GetCloudAPIConfig 拿到 maxQueriesPerSecond（无 Get Cloud APIs 权限时保留默认限速）
	var qps float64
	cfg, err := d.rpc.GetCloudAPIConfig(ctx, &clouddrivepb.GetCloudAPIConfigRequest{
		CloudName: cloudName,
		UserName:  userName,
	})
	if err != nil {
		slog.Debug("[CloudDrive2] could not fetch cloud API config, using default QPS",
			"cloudName", cloudName, "userName", userName, "defaultQPS", cloudDriveDefaultQPS, "error", err)
	} else {
		qps = cfg.GetMaxQueriesPerSecond()
	}

	d.savePath = canonicalPath
	d.cloudName = cloudName
	d.cloudAcctID = userName
	if qps > 0 {
		d.limiter.SetLimit(rate.Limit(qps))
	}

	slog.Debug("[CloudDrive2] resolved cloud",
		"path", canonicalPath, "name", cloudName, "accountId", userName, "qps", qps)
	return nil
}

// ensureFolder 利用 CloudDrive2 的 CreateFolder 原生递归幂等特性（mkdir -p）确保目标目录存在。
func (d *CloudDriveDownloader) ensureFolder(ctx context.Context, fullPath string) error {
	parent := path.Dir(fullPath)
	name := path.Base(fullPath)
	// 云盘根路径（如 /115open）本身不能用 CreateFolder 创建
	if parent == "/" {
		return nil
	}

	res, err := d.rpc.CreateFolder(ctx, &clouddrivepb.CreateFolderRequest{
		ParentPath: parent,
		FolderName: name,
	})
	if err != nil {
		return classifyGRPC(ctx, "CloudDrive2 CreateFolder", err)
	}
	if !res.GetResult().GetSuccess() {
		return fmt.Errorf("[CloudDrive2] create folder %s failed: %s", fullPath, res.GetResult().GetErrorMessage())
	}
	return nil
}

// Add submits a magnet URI to CloudDrive2 offline download queue.
// Returns the primary info hash already known from TorrentInfo since CloudDrive2
// returns empty ResultFilePaths in the AddOfflineFiles response.
// 1. 乐观模式：先直接提交 AddOfflineFiles，仅当返回 codes.NotFound（目标目录不存在）时调用 CreateFolder（原生递归幂等）补建并重试一次
// 2. 逐条提交磁力（Hybrid V1+V2 与纯 V1 均直接支持），并传 CheckFolderAfterSecs 自动刷新目标目录缓存
func (d *CloudDriveDownloader) Add(ctx context.Context, torrentInfo *TorrentInfo, savePath string) (string, error) {
	if torrentInfo.MagnetURI == "" {
		return "", fmt.Errorf("[CloudDrive2] magnet URI required for offline download")
	}

	targetFolder := d.resolvePath(savePath)
	req := &clouddrivepb.AddOfflineFileRequest{
		Urls:                 torrentInfo.MagnetURI,
		ToFolder:             targetFolder,
		CheckFolderAfterSecs: proto.Uint64(cloudDriveCheckFolderAfterSecs),
	}

	result, err := d.rpc.AddOfflineFiles(ctx, req)
	if err != nil && status.Code(err) == codes.NotFound {
		// 目标目录不存在，补建后重试一次
		if mkErr := d.ensureFolder(ctx, targetFolder); mkErr != nil {
			return "", mkErr
		}
		result, err = d.rpc.AddOfflineFiles(ctx, req)
	}
	if err != nil {
		return "", classifyGRPC(ctx, "CloudDrive2 AddOfflineFiles", err)
	}
	if !result.GetSuccess() {
		return "", fmt.Errorf("[CloudDrive2] add offline failed: %s", result.GetErrorMessage())
	}

	return strings.ToLower(torrentInfo.Hash), nil
}

// listOfflineFiles 使用 ListAllOfflineFiles（1-based 分页）拉取离线任务列表，
// 避免 ListOfflineFilesByPath 仅查单层目录或单页截断的问题，最多拉取前 cloudDriveMaxOfflinePages 页防止历史任务过多时无效翻页。
func (d *CloudDriveDownloader) listOfflineFiles(ctx context.Context) ([]*clouddrivepb.OfflineFile, error) {
	if d.cloudName == "" || d.cloudAcctID == "" {
		return nil, fmt.Errorf("[CloudDrive2] cloud account info not initialized: call Check first")
	}

	var all []*clouddrivepb.OfflineFile
	for page := uint32(1); page <= cloudDriveMaxOfflinePages; page++ {
		res, err := d.rpc.ListAllOfflineFiles(ctx, &clouddrivepb.OfflineFileListAllRequest{
			CloudName:      d.cloudName,
			CloudAccountId: d.cloudAcctID,
			Page:           page,
		})
		if err != nil {
			return nil, classifyGRPC(ctx, "CloudDrive2 ListAllOfflineFiles", err)
		}
		files := res.GetOfflineFiles()
		all = append(all, files...)
		if len(files) == 0 || page >= res.GetPageCount() {
			break
		}
	}
	return all, nil
}

// ListTorrents 批量拉取离线下载列表并映射为统一的 TorrentDownloadInfo（不做按 hash 检查，由上层统一匹配）。
// 实测中 115open 会出现 status=OFFLINE_DOWNLOADING 但 percendDone=100.0% 的中间态，
// 因此严格以 OFFLINE_FINISHED 判断完成，OFFLINE_ERROR 标记为 DownloadStatusError。
// 同时缓存 hash -> (FileId, Name)，供后续 ListFiles 直接定位落盘目录。
func (d *CloudDriveDownloader) ListTorrents(ctx context.Context) ([]*TorrentDownloadInfo, error) {
	files, err := d.listOfflineFiles(ctx)
	if err != nil {
		return nil, err
	}

	result := make([]*TorrentDownloadInfo, 0, len(files))

	d.mu.Lock()
	for _, f := range files {
		hash := strings.ToLower(f.GetInfoHash())
		d.offlineMeta[hash] = cloudDriveOfflineMeta{
			fileID: f.GetFileId(),
			name:   f.GetName(),
		}

		info := &TorrentDownloadInfo{
			Hash:     hash,
			Name:     f.GetName(),
			SavePath: d.savePath,
			Status:   DownloadStatusDownloading,
			ETA:      -1,
		}
		switch f.GetStatus() {
		case clouddrivepb.OfflineFileStatus_OFFLINE_FINISHED:
			info.Status = DownloadStatusCompleted
			info.ETA = 0
		case clouddrivepb.OfflineFileStatus_OFFLINE_ERROR:
			info.Status = DownloadStatusError
		}
		result = append(result, info)
	}
	d.mu.Unlock()

	return result, nil
}

// ListFiles lists downloaded files for the offline task identified by ref.
// 对于 115open，单文件种子也会强包一层同名目录，且 OfflineFile.FileId == CloudDriveFile.Id。
// 直接按 ref.SavePath 解析目标季目录（不依赖进程内存目录缓存，重启可恢复），
// 优先复用 ListTorrents 缓存的 FileId / Name，未命中时再回退查离线列表；
// 因目录缓存默认不过期（dirCacheTTL=0），统一使用 ForceRefresh: true 定位目录并递归收集文件，
// 返回的 TorrentFile.Key 为 CloudDrive2 完整虚拟路径，TorrentFile.Name 为纯文件名。
func (d *CloudDriveDownloader) ListFiles(ctx context.Context, ref TorrentRef) ([]TorrentFile, error) {
	lowerHash := strings.ToLower(ref.Hash)
	d.mu.RLock()
	meta := d.offlineMeta[lowerHash]
	d.mu.RUnlock()

	fileID := meta.fileID
	taskName := meta.name
	if fileID == "" && taskName == "" {
		files, err := d.listOfflineFiles(ctx)
		if err != nil {
			return nil, err
		}
		var found bool
		for _, f := range files {
			if strings.EqualFold(f.GetInfoHash(), ref.Hash) {
				fileID = f.GetFileId()
				taskName = f.GetName()
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("[CloudDrive2] offline task not found: %s", ref.Hash)
		}
		d.mu.Lock()
		d.offlineMeta[lowerHash] = cloudDriveOfflineMeta{
			fileID: fileID,
			name:   taskName,
		}
		d.mu.Unlock()
	}

	baseFolder := d.resolvePath(ref.SavePath)
	entries, err := d.listSubFiles(ctx, baseFolder, true)
	if err != nil {
		return nil, err
	}

	// 优先用 OfflineFile.FileId 精确匹配，其次回退按 Name 匹配
	var target *clouddrivepb.CloudDriveFile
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
		return nil, fmt.Errorf("[CloudDrive2] downloaded entry not found in %s (name=%q, fileId=%q)", baseFolder, taskName, fileID)
	}

	if !target.GetIsDirectory() {
		return []TorrentFile{{
			Key:  target.GetFullPathName(),
			Name: target.GetName(),
		}}, nil
	}
	return d.collectFiles(ctx, target.GetFullPathName())
}

// collectFiles 递归列出目录下的所有非目录文件（Key 为完整虚拟路径，Name 为纯文件名）。
func (d *CloudDriveDownloader) collectFiles(ctx context.Context, dirPath string) ([]TorrentFile, error) {
	subs, err := d.listSubFiles(ctx, dirPath, true)
	if err != nil {
		return nil, err
	}
	files := make([]TorrentFile, 0, len(subs))
	for _, sub := range subs {
		if sub.GetIsDirectory() {
			nested, err := d.collectFiles(ctx, sub.GetFullPathName())
			if err != nil {
				return nil, err
			}
			files = append(files, nested...)
			continue
		}
		files = append(files, TorrentFile{
			Key:  sub.GetFullPathName(),
			Name: sub.GetName(),
		})
	}
	return files, nil
}

// listSubFiles collects all file entries from the streaming GetSubFiles RPC.
func (d *CloudDriveDownloader) listSubFiles(ctx context.Context, dirPath string, forceRefresh bool) ([]*clouddrivepb.CloudDriveFile, error) {
	stream, err := d.rpc.GetSubFiles(ctx, &clouddrivepb.ListSubFileRequest{
		Path:         dirPath,
		ForceRefresh: forceRefresh,
	})
	if err != nil {
		return nil, classifyGRPC(ctx, "CloudDrive2 GetSubFiles", err)
	}

	var all []*clouddrivepb.CloudDriveFile
	for {
		reply, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, classifyGRPC(ctx, "CloudDrive2 GetSubFiles", err)
		}
		all = append(all, reply.GetSubFiles()...)
	}
	return all, nil
}

// moveFiles 执行 MoveFile RPC（调用方已确保 destPath 存在且路径已规范化）。
func (d *CloudDriveDownloader) moveFiles(ctx context.Context, resolvedPaths []string, destPath string) error {
	result, err := d.rpc.MoveFile(ctx, &clouddrivepb.MoveFileRequest{
		TheFilePaths: resolvedPaths,
		DestPath:     destPath,
	})
	if err != nil {
		return classifyGRPC(ctx, "CloudDrive2 MoveFile", err)
	}
	if !result.GetSuccess() {
		return fmt.Errorf("[CloudDrive2] move failed: %s", result.GetErrorMessage())
	}
	return nil
}

// removeEmptyDir 判空后删除空外壳目录（GetFileDetailProperties 递归统计文件数，无残留文件即可直接删最外层外壳；失败仅记 Warn）。
func (d *CloudDriveDownloader) removeEmptyDir(ctx context.Context, dir string) {
	props, err := d.rpc.GetFileDetailProperties(ctx, &clouddrivepb.FileRequest{Path: dir})
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("[CloudDrive2] 检查目录是否为空失败，跳过清理", "dir", dir, "error", err)
		}
		return
	}
	if props.GetTotalFileCount() > 0 {
		return
	}

	res, err := d.rpc.DeleteFile(ctx, &clouddrivepb.FileRequest{Path: dir})
	if err != nil || !res.GetSuccess() {
		if ctx.Err() == nil {
			slog.Warn("[CloudDrive2] 删除空外壳目录失败", "dir", dir, "error", err, "message", res.GetErrorMessage())
		}
	}
}

// RenameFiles 按计划批量重命名/整理 CloudDrive2 文件。
// 以 ref.SavePath 作为目标季目录，与 qBittorrent 语义对齐，按三步执行：
//  1. 逐个 RenameFile 在原目录改名（跳过已同名项）
//  2. 一次 MoveFile 将外壳子目录下的文件批量移到目标季目录
//  3. 对最外层外壳目录用 GetFileDetailProperties 确认无残留文件后 DeleteFile 清理
func (d *CloudDriveDownloader) RenameFiles(ctx context.Context, ref TorrentRef, plans []RenamePlan) error {
	if len(plans) == 0 {
		return nil
	}
	if strings.TrimSpace(ref.SavePath) == "" {
		return fmt.Errorf("[CloudDrive2] savePath is required for RenameFiles")
	}

	destDir := d.resolvePath(ref.SavePath)
	destPrefix := destDir + "/"

	var toMove []string
	wrapperDirs := make(map[string]struct{})

	for _, plan := range plans {
		fullOldPath := d.resolvePath(plan.Key)
		oldDir := path.Dir(fullOldPath)
		oldName := path.Base(fullOldPath)
		inWrapper := strings.HasPrefix(oldDir, destPrefix)

		if !inWrapper && oldName == plan.NewName {
			continue
		}

		currentPath := fullOldPath
		if oldName != plan.NewName {
			result, err := d.rpc.RenameFile(ctx, &clouddrivepb.RenameFileRequest{
				TheFilePath: currentPath,
				NewName:     plan.NewName,
			})
			if err != nil {
				return classifyGRPC(ctx, "CloudDrive2 RenameFile", err)
			}
			if !result.GetSuccess() {
				return fmt.Errorf("[CloudDrive2] rename failed: %s", result.GetErrorMessage())
			}
			currentPath = path.Join(oldDir, plan.NewName)
		}

		if inWrapper {
			toMove = append(toMove, currentPath)
			topDir, _, _ := strings.Cut(strings.TrimPrefix(oldDir, destPrefix), "/")
			wrapperDirs[path.Join(destDir, topDir)] = struct{}{}
		}
	}

	if len(toMove) == 0 {
		return nil
	}
	if err := d.moveFiles(ctx, toMove, destDir); err != nil {
		return err
	}
	for dir := range wrapperDirs {
		d.removeEmptyDir(ctx, dir)
	}
	return nil
}

// Move moves files (identified by their CloudDrive2 paths) to newLocation.
// 移动前先通过 CreateFolder 确保目标目录存在，避免 MoveFile 返回 NotFound。
func (d *CloudDriveDownloader) Move(ctx context.Context, filePaths []string, newLocation string) error {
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

	return d.moveFiles(ctx, resolved, destPath)
}

// Delete removes offline download tasks by their info hashes.
func (d *CloudDriveDownloader) Delete(ctx context.Context, hashes []string) error {
	// 只是无法删除文件，到也是小问题
	if d.cloudName == "" || d.cloudAcctID == "" {
		return fmt.Errorf("[CloudDrive2] cloud account info not initialized: call Check first")
	}

	result, err := d.rpc.RemoveOfflineFiles(ctx, &clouddrivepb.RemoveOfflineFilesRequest{
		CloudName:      d.cloudName,
		CloudAccountId: d.cloudAcctID,
		InfoHashes:     hashes,
		DeleteFiles:    true,
	})
	if err != nil {
		return classifyGRPC(ctx, "CloudDrive2 RemoveOfflineFiles", err)
	}
	if !result.GetSuccess() {
		return fmt.Errorf("[CloudDrive2] delete failed: %s", result.GetErrorMessage())
	}

	d.mu.Lock()
	for _, h := range hashes {
		delete(d.offlineMeta, strings.ToLower(h))
	}
	d.mu.Unlock()
	return nil
}
