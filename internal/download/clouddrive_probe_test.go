//go:build clouddrive_probe

package download

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/download/clouddrivepb"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
)

// cloudPathFromPath 提取云盘根路径段，如 "/115open/dir" -> "/115open"。
func cloudPathFromPath(p string) string {
	p = path.Clean("/" + strings.TrimSpace(p))
	if p == "/" {
		return ""
	}
	if idx := strings.IndexByte(p[1:], '/'); idx >= 0 {
		return p[:idx+1]
	}
	return p
}

// probeEnv 封装 115Open + CloudDrive2 实测探针的公共连接、鉴权、限流与沙箱清理。
//
// 环境变量：
//   - CD2_HOST:              默认 127.0.0.1:19798
//   - CD2_TOKEN:             必填，API Token（为空时跳过测试）
//   - CD2_TEST_PARENT:       测试父目录，默认 /115Open
//   - CD2_TEST_MAGNET:       可选，指定用于离线进度与落盘实测的磁力链接
//   - CD2_KEEP_TEST_DATA:    设为 "1" 时不自动删除沙箱和离线任务，便于人工查看现场
//   - CD2_POLL_TIMEOUT_SECS: Stage 3 轮询超时秒数，默认 45
type probeEnv struct {
	t           *testing.T
	host        string
	token       string
	parentDir   string
	keepData    bool
	conn        *grpc.ClientConn
	rpc         clouddrivepb.CloudDriveFileSrvClient
	limiter     *rate.Limiter
	cloudName   string
	cloudAcctID string
	cloudPath   string
}

func newProbeEnv(t *testing.T) *probeEnv {
	t.Helper()

	token := strings.TrimSpace(os.Getenv("CD2_TOKEN"))
	if token == "" {
		t.Skip("CD2_TOKEN 未设置，跳过真实 CloudDrive2 API 探针测试")
	}

	host := strings.TrimSpace(os.Getenv("CD2_HOST"))
	if host == "" {
		host = "127.0.0.1:19798"
	}

	parentDir := strings.TrimSpace(os.Getenv("CD2_TEST_PARENT"))
	if parentDir == "" {
		parentDir = "/115Open"
	}
	if !strings.HasPrefix(parentDir, "/") {
		parentDir = "/" + parentDir
	}
	parentDir = strings.TrimRight(parentDir, "/")
	if parentDir == "" {
		parentDir = "/115Open"
	}

	conn, err := grpc.NewClient(host, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("连接 CloudDrive2 (%s) 失败: %v", host, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	env := &probeEnv{
		t:         t,
		host:      host,
		token:     token,
		parentDir: parentDir,
		keepData:  os.Getenv("CD2_KEEP_TEST_DATA") == "1",
		conn:      conn,
		rpc:       clouddrivepb.NewCloudDriveFileSrvClient(conn),
		limiter:   rate.NewLimiter(rate.Limit(1.0), 1), // 保底 1 QPS，拿到配置后再更新
	}
	env.resolveCloud()
	return env
}

func (e *probeEnv) ctx(timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+e.token), cancel
}

func (e *probeEnv) wait() {
	e.t.Helper()
	if err := e.limiter.Wait(context.Background()); err != nil {
		e.t.Fatalf("rate limiter wait failed: %v", err)
	}
}

func (e *probeEnv) resolveCloud() {
	e.t.Helper()
	e.wait()
	ctx, cancel := e.ctx(15 * time.Second)
	defer cancel()

	apis, err := e.rpc.GetAllCloudApis(ctx, &emptypb.Empty{})
	if err != nil {
		e.t.Logf("[info] GetAllCloudApis 不可用，回退使用 FindFileByPath 获取 CloudAPI: %s", formatRPCError(err))
		e.wait()
		fCtx, fCancel := e.ctx(10 * time.Second)
		f, fErr := e.rpc.FindFileByPath(fCtx, &clouddrivepb.FindFileByPathRequest{Path: e.parentDir})
		fCancel()
		if fErr != nil {
			e.t.Logf("[warn] FindFileByPath 回退失败: %s", formatRPCError(fErr))
			return
		}
		if ca := f.GetCloudAPI(); ca != nil {
			e.cloudName = ca.GetName()
			e.cloudAcctID = ca.GetUserName()
			e.cloudPath = cloudPathFromPath(f.GetFullPathName())
			e.t.Logf("[init] 通过 FindFileByPath 解析云盘 cloud=%s account=%s path=%s（保持默认 1 QPS）",
				e.cloudName, e.cloudAcctID, e.cloudPath)
		}
		return
	}
	target := cloudPathFromPath(e.parentDir)
	for _, api := range apis.GetApis() {
		if api.GetPath() == target {
			e.cloudName = api.GetName()
			e.cloudAcctID = api.GetUserName()
			e.cloudPath = api.GetPath()
			break
		}
	}
	if e.cloudName == "" && len(apis.GetApis()) > 0 {
		first := apis.GetApis()[0]
		e.cloudName = first.GetName()
		e.cloudAcctID = first.GetUserName()
		e.cloudPath = first.GetPath()
		e.t.Logf("[warn] 未匹配到 %q，回退第一个云盘 name=%q path=%q", target, e.cloudName, e.cloudPath)
	}

	if e.cloudName != "" && e.cloudAcctID != "" {
		e.wait()
		cfgCtx, cfgCancel := e.ctx(10 * time.Second)
		defer cfgCancel()
		cfg, err := e.rpc.GetCloudAPIConfig(cfgCtx, &clouddrivepb.GetCloudAPIConfigRequest{
			CloudName: e.cloudName,
			UserName:  e.cloudAcctID,
		})
		if err != nil {
			e.t.Logf("[warn] GetCloudAPIConfig 失败，保持默认 1 QPS: %s", formatRPCError(err))
			return
		}
		if qps := cfg.GetMaxQueriesPerSecond(); qps > 0 {
			e.limiter = rate.NewLimiter(rate.Limit(qps), 1)
			e.t.Logf("[init] 已应用云盘限速 cloud=%s account=%s qps=%.2f", e.cloudName, e.cloudAcctID, qps)
		}
	}
}

// createSandbox 在 parentDir 下创建独立测试沙箱目录，并注册自动清理。
func (e *probeEnv) createSandbox(tag string) (sandboxPath, sandboxName string) {
	e.t.Helper()
	sandboxName = fmt.Sprintf("GotoBangumi_Probe_%s_%d", tag, time.Now().Unix())
	sandboxPath = path.Join(e.parentDir, sandboxName)

	e.wait()
	ctx, cancel := e.ctx(15 * time.Second)
	defer cancel()

	res, err := e.rpc.CreateFolder(ctx, &clouddrivepb.CreateFolderRequest{
		ParentPath: e.parentDir,
		FolderName: sandboxName,
	})
	if err != nil {
		e.t.Fatalf("创建沙箱目录 %s 失败: %s", sandboxPath, formatRPCError(err))
	}
	if !res.GetResult().GetSuccess() {
		e.t.Fatalf("创建沙箱目录 %s 返回失败: msg=%q", sandboxPath, res.GetResult().GetErrorMessage())
	}
	e.t.Logf("[sandbox] 创建成功: %s (id=%s)", sandboxPath, res.GetFolderCreated().GetId())

	e.t.Cleanup(func() {
		if e.keepData {
			e.t.Logf("[cleanup] CD2_KEEP_TEST_DATA=1，保留沙箱目录: %s", sandboxPath)
			return
		}
		e.wait()
		cCtx, cCancel := e.ctx(15 * time.Second)
		defer cCancel()
		delRes, delErr := e.rpc.DeleteFile(cCtx, &clouddrivepb.FileRequest{Path: sandboxPath})
		if delErr != nil {
			e.t.Logf("[cleanup] 删除沙箱目录 %s 失败: %s", sandboxPath, formatRPCError(delErr))
			return
		}
		e.t.Logf("[cleanup] 删除沙箱目录 %s: success=%v msg=%q", sandboxPath, delRes.GetSuccess(), delRes.GetErrorMessage())
	})
	return sandboxPath, sandboxName
}

func (e *probeEnv) cleanupOfflineHashes(hashes []string, deleteFiles bool) {
	if len(hashes) == 0 {
		return
	}
	e.t.Cleanup(func() {
		if e.keepData {
			e.t.Logf("[cleanup] CD2_KEEP_TEST_DATA=1，保留离线任务: %v", hashes)
			return
		}
		if e.cloudName == "" || e.cloudAcctID == "" {
			return
		}
		e.wait()
		ctx, cancel := e.ctx(15 * time.Second)
		defer cancel()
		res, err := e.rpc.RemoveOfflineFiles(ctx, &clouddrivepb.RemoveOfflineFilesRequest{
			CloudName:      e.cloudName,
			CloudAccountId: e.cloudAcctID,
			DeleteFiles:    deleteFiles,
			InfoHashes:     hashes,
		})
		if err != nil {
			e.t.Logf("[cleanup] RemoveOfflineFiles(%v) 失败: %s", hashes, formatRPCError(err))
			return
		}
		e.t.Logf("[cleanup] RemoveOfflineFiles(%v, deleteFiles=%v): success=%v msg=%q",
			hashes, deleteFiles, res.GetSuccess(), res.GetErrorMessage())
	})
}

func (e *probeEnv) listSubFiles(dirPath string, forceRefresh bool, checkExpires *bool) ([]*clouddrivepb.CloudDriveFile, error) {
	e.wait()
	ctx, cancel := e.ctx(20 * time.Second)
	defer cancel()

	stream, err := e.rpc.GetSubFiles(ctx, &clouddrivepb.ListSubFileRequest{
		Path:         dirPath,
		ForceRefresh: forceRefresh,
		CheckExpires: checkExpires,
	})
	if err != nil {
		return nil, err
	}
	var all []*clouddrivepb.CloudDriveFile
	for {
		reply, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return all, err
		}
		all = append(all, reply.GetSubFiles()...)
	}
	return all, nil
}

// createSmallFile 在指定目录创建并立即上传一个小文件，便于快速测试 Rename / Move。
func (e *probeEnv) createSmallFile(parentDir, fileName, content string) string {
	e.t.Helper()
	e.wait()
	ctx, cancel := e.ctx(20 * time.Second)
	defer cancel()

	cr, err := e.rpc.CreateFile(ctx, &clouddrivepb.CreateFileRequest{
		ParentPath: parentDir,
		FileName:   fileName,
	})
	if err != nil {
		e.t.Fatalf("CreateFile(%s, %s) 失败: %s", parentDir, fileName, formatRPCError(err))
	}
	handle := cr.GetFileHandle()

	e.wait()
	data := []byte(content)
	wr, err := e.rpc.WriteToFile(ctx, &clouddrivepb.WriteFileRequest{
		FileHandle:        handle,
		StartPos:          0,
		Length:            uint64(len(data)),
		Buffer:            data,
		CloseFile:         true,
		UploadImmediately: proto.Bool(true),
	})
	if err != nil {
		// 若写入失败，兜底尝试关闭句柄
		_, _ = e.rpc.CloseFile(ctx, &clouddrivepb.CloseFileRequest{
			FileHandle:        handle,
			UploadImmediately: proto.Bool(true),
		})
		e.t.Fatalf("WriteToFile(%s/%s) 失败: %s", parentDir, fileName, formatRPCError(err))
	}
	fullPath := path.Join(parentDir, fileName)
	e.t.Logf("[setup] CreateFile+WriteToFile(uploadImmediately=true) %s -> bytesWritten=%d", fullPath, wr.GetBytesWritten())
	return fullPath
}

func loadTestTorrent(t *testing.T, relPath string) *TorrentInfo {
	t.Helper()
	absPath, err := filepath.Abs(relPath)
	if err != nil {
		t.Fatalf("abs path %s: %v", relPath, err)
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		t.Fatalf("read %s: %v", absPath, err)
	}
	info, err := ParseTorrent(raw)
	if err != nil {
		t.Fatalf("ParseTorrent(%s): %v", absPath, err)
	}
	return info
}

func formatRPCError(err error) string {
	if err == nil {
		return "<nil>"
	}
	if st, ok := status.FromError(err); ok {
		return fmt.Sprintf("grpc_code=%s msg=%q", st.Code(), st.Message())
	}
	return err.Error()
}

func formatOfflineFile(f *clouddrivepb.OfflineFile) string {
	return fmt.Sprintf("name=%q hash=%q status=%s done=%.1f%% size=%d peers=%d fileId=%q parentId=%q addTime=%d url=%q",
		f.GetName(), f.GetInfoHash(), f.GetStatus().String(), f.GetPercendDone(),
		f.GetSize(), f.GetPeers(), f.GetFileId(), f.GetParentId(), f.GetAddTime(), f.GetUrl())
}

// ============================================================================
// Stage 0: 能力摸底（只读）
// ============================================================================

func TestProbe0_Capabilities(t *testing.T) {
	env := newProbeEnv(t)

	// 0.1 GetSystemInfo (免鉴权)
	t.Run("0.1_GetSystemInfo", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		defer cancel()
		info, err := env.rpc.GetSystemInfo(ctx, &emptypb.Empty{})
		if err != nil {
			t.Logf("GetSystemInfo 失败: %s", formatRPCError(err))
			return
		}
		t.Logf("IsLogin=%v SystemReady=%v UserName=%q FullUserName=%q HasError=%v SystemMessage=%q",
			info.GetIsLogin(), info.GetSystemReady(), info.GetUserName(), info.GetFullUserName(),
			info.GetHasError(), info.GetSystemMessage())
	})

	// 0.2 GetApiTokenInfo (免鉴权，核对 rootDir 和权限位)
	t.Run("0.2_GetApiTokenInfo", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		defer cancel()
		info, err := env.rpc.GetApiTokenInfo(ctx, &clouddrivepb.StringValue{Value: env.token})
		if err != nil {
			t.Logf("GetApiTokenInfo 失败: %s", formatRPCError(err))
			return
		}
		p := info.GetPermissions()
		t.Logf("friendlyName=%q rootDir=%q expiresIn=%d",
			info.GetFriendlyName(), info.GetRootDir(), info.GetExpiresIn())
		t.Logf("permissions: list=%v search=%v createFolder=%v createFile=%v write=%v rename=%v move=%v delete=%v",
			p.GetAllowList(), p.GetAllowSearch(), p.GetAllowCreateFolder(), p.GetAllowCreateFile(),
			p.GetAllowWrite(), p.GetAllowRename(), p.GetAllowMove(), p.GetAllowDelete())
		t.Logf("permissions(cloud): addOffline=%v listOffline=%v modifyOffline=%v viewProps=%v spaceInfo=%v pushMsg=%v getCloudApis=%v getSysSettings=%v modSysSettings=%v",
			p.GetAllowAddOfflineDownload(), p.GetAllowListOfflineDownloads(), p.GetAllowModifyOfflineDownloads(),
			p.GetAllowViewProperties(), p.GetAllowGetSpaceInfo(), p.GetAllowPushMessage(),
			p.GetAllowGetCloudApis(), p.GetAllowGetSystemSettings(), p.GetAllowModifySystemSettings())
	})

	// 0.3 GetAllCloudApis + GetCloudAPIConfig + GetCloudAPIQps
	t.Run("0.3_CloudApisAndQps", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		defer cancel()
		apis, err := env.rpc.GetAllCloudApis(ctx, &emptypb.Empty{})
		if err != nil {
			t.Fatalf("GetAllCloudApis 失败: %s", formatRPCError(err))
		}
		for i, a := range apis.GetApis() {
			t.Logf("CloudAPI[%d]: name=%q userName=%q nickName=%q path=%q readOnly=%v isLocked=%v supportQpsLimit=%v eventListenerRunning=%v",
				i, a.GetName(), a.GetUserName(), a.GetNickName(), a.GetPath(),
				a.GetReadOnly(), a.GetIsLocked(), a.GetSupportQpsLimit(), a.GetIsCloudEventListenerRunning())
		}

		if env.cloudName != "" {
			env.wait()
			cfg, err := env.rpc.GetCloudAPIConfig(ctx, &clouddrivepb.GetCloudAPIConfigRequest{
				CloudName: env.cloudName,
				UserName:  env.cloudAcctID,
			})
			if err != nil {
				t.Logf("GetCloudAPIConfig 失败: %s", formatRPCError(err))
			} else {
				t.Logf("CloudAPIConfig(%s/%s): maxQPS=%.2f maxQPSLimit=%.2f",
					env.cloudName, env.cloudAcctID, cfg.GetMaxQueriesPerSecond(), cfg.GetMaxQueriesPerSecondLimit())
			}
		}

		env.wait()
		qpsList, err := env.rpc.GetCloudAPIQps(ctx, &emptypb.Empty{})
		if err != nil {
			t.Logf("GetCloudAPIQps 失败: %s", formatRPCError(err))
		} else {
			t.Logf("GetCloudAPIQps 返回 %d 条活跃记录:", len(qpsList.GetApis()))
			for _, q := range qpsList.GetApis() {
				t.Logf("  name=%q path=%q qps=%.2f qpsLimit=%.2f", q.GetName(), q.GetPath(), q.GetQps(), q.GetQpsLimit())
			}
		}
	})

	// 0.4 FindFileByPath 探测 115Open 目标父目录能力位
	t.Run("0.4_TargetFolderCapabilities", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		defer cancel()
		f, err := env.rpc.FindFileByPath(ctx, &clouddrivepb.FindFileByPathRequest{
			ParentPath: "",
			Path:       env.parentDir,
		})
		if err != nil {
			t.Logf("FindFileByPath(%q) 失败: %s", env.parentDir, formatRPCError(err))
			return
		}
		t.Logf("path=%q id=%q name=%q fullPath=%q isDir=%v readOnly=%v",
			env.parentDir, f.GetId(), f.GetName(), f.GetFullPathName(), f.GetIsDirectory(), f.GetReadOnly())
		if ca := f.GetCloudAPI(); ca != nil {
			t.Logf("embedded CloudAPI: name=%q userName=%q nickName=%q path=%q readOnly=%v eventListenerRunning=%v",
				ca.GetName(), ca.GetUserName(), ca.GetNickName(), ca.GetPath(), ca.GetReadOnly(), ca.GetIsCloudEventListenerRunning())
		} else {
			t.Logf("embedded CloudAPI: <nil>")
		}
		t.Logf("capabilities: canOfflineDownload=%v supportOfflineMgmt=%v canSearch=%v canSyncFromCloud=%v hasDetailProps=%v dirCacheTTL=%d",
			f.GetCanOfflineDownload(), f.GetSupportOfflineDownloadManagement(),
			f.GetCanSearch(), f.GetCanSyncFileChangesFromCloud(),
			f.GetHasDetailProperties(), f.GetDirCacheTimeToLiveSecs())
	})

	// 0.5 GetSpaceInfo + GetOfflineQuotaInfo
	t.Run("0.5_SpaceAndOfflineQuota", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		defer cancel()

		sp, err := env.rpc.GetSpaceInfo(ctx, &clouddrivepb.FileRequest{Path: env.parentDir})
		if err != nil {
			t.Logf("GetSpaceInfo 失败: %s", formatRPCError(err))
		} else {
			t.Logf("SpaceInfo: total=%d used=%d free=%d", sp.GetTotalSpace(), sp.GetUsedSpace(), sp.GetFreeSpace())
		}

		if env.cloudName != "" {
			env.wait()
			q, err := env.rpc.GetOfflineQuotaInfo(ctx, &clouddrivepb.OfflineQuotaRequest{
				CloudName:      env.cloudName,
				CloudAccountId: env.cloudAcctID,
				Path:           proto.String(env.parentDir),
			})
			if err != nil {
				t.Logf("GetOfflineQuotaInfo(cloud=%s, acct=%s) 失败: %s", env.cloudName, env.cloudAcctID, formatRPCError(err))
			} else {
				t.Logf("OfflineQuotaInfo: total=%d used=%d left=%d", q.GetTotal(), q.GetUsed(), q.GetLeft())
			}
		}
	})
}

// ============================================================================
// Stage 1: 目录确认、创建、属性与搜索对比
// ============================================================================

func TestProbe1_FolderAPIs(t *testing.T) {
	env := newProbeEnv(t)
	sandbox, sandboxName := env.createSandbox("folder")

	// 1.1 FindFileByPath 存在 vs 不存在（两种入参方式对比）
	t.Run("1.1_FindFileByPath", func(t *testing.T) {
		cases := []struct {
			name       string
			parentPath string
			subPath    string
		}{
			{"存在-全路径", "", sandbox},
			{"存在-父路径+子名", env.parentDir, sandboxName},
			{"不存在-全路径", "", path.Join(sandbox, "not_exist_dir")},
			{"不存在-父路径+子名", sandbox, "not_exist_dir"},
		}
		for _, tc := range cases {
			env.wait()
			ctx, cancel := env.ctx(10 * time.Second)
			f, err := env.rpc.FindFileByPath(ctx, &clouddrivepb.FindFileByPathRequest{
				ParentPath: tc.parentPath,
				Path:       tc.subPath,
			})
			cancel()
			if err != nil {
				t.Logf("[%s] parent=%q path=%q -> ERR: %s", tc.name, tc.parentPath, tc.subPath, formatRPCError(err))
			} else {
				t.Logf("[%s] parent=%q path=%q -> OK: id=%q name=%q fullPath=%q isDir=%v",
					tc.name, tc.parentPath, tc.subPath, f.GetId(), f.GetName(), f.GetFullPathName(), f.GetIsDirectory())
			}
		}
	})

	// 1.2 CreateFolder 四种边界：单级、重复创建、多级含斜杠、父目录不存在
	t.Run("1.2_CreateFolder_Boundaries", func(t *testing.T) {
		cases := []struct {
			name       string
			parentPath string
			folderName string
		}{
			{"单级创建", sandbox, "level1"},
			{"重复创建同名", sandbox, "level1"},
			{"多级带斜杠", sandbox, "multi/nested/dir"},
			{"父目录不存在", path.Join(sandbox, "ghost_parent"), "child"},
		}
		for _, tc := range cases {
			env.wait()
			ctx, cancel := env.ctx(15 * time.Second)
			res, err := env.rpc.CreateFolder(ctx, &clouddrivepb.CreateFolderRequest{
				ParentPath: tc.parentPath,
				FolderName: tc.folderName,
			})
			cancel()
			if err != nil {
				t.Logf("[%s] parent=%q name=%q -> ERR: %s", tc.name, tc.parentPath, tc.folderName, formatRPCError(err))
			} else {
				t.Logf("[%s] parent=%q name=%q -> success=%v msg=%q created(id=%q name=%q fullPath=%q)",
					tc.name, tc.parentPath, tc.folderName,
					res.GetResult().GetSuccess(), res.GetResult().GetErrorMessage(),
					res.GetFolderCreated().GetId(), res.GetFolderCreated().GetName(), res.GetFolderCreated().GetFullPathName())
			}
		}

		// 检查实际沙箱下到底建出了什么
		subs, err := env.listSubFiles(sandbox, true, nil)
		if err != nil {
			t.Logf("GetSubFiles(%s, force=true) 失败: %s", sandbox, formatRPCError(err))
		} else {
			t.Logf("沙箱实际子项 (%d 个):", len(subs))
			for _, s := range subs {
				t.Logf("  name=%q fullPath=%q isDir=%v id=%q", s.GetName(), s.GetFullPathName(), s.GetIsDirectory(), s.GetId())
			}
		}
	})

	// 1.3 GetFileDetailProperties / GetSearchResults / GetMetaData / DeleteFile
	t.Run("1.3_PropsSearchMetaDelete", func(t *testing.T) {
		level1Path := path.Join(sandbox, "level1")

		// 空目录 vs 非空目录属性
		for _, p := range []string{level1Path, sandbox} {
			env.wait()
			ctx, cancel := env.ctx(10 * time.Second)
			props, err := env.rpc.GetFileDetailProperties(ctx, &clouddrivepb.FileRequest{Path: p})
			cancel()
			if err != nil {
				t.Logf("GetFileDetailProperties(%s) -> ERR: %s", p, formatRPCError(err))
			} else {
				t.Logf("GetFileDetailProperties(%s) -> files=%d folders=%d size=%d",
					p, props.GetTotalFileCount(), props.GetTotalFolderCount(), props.GetTotalSize())
			}
		}

		// GetMetaData
		env.wait()
		mCtx, mCancel := env.ctx(10 * time.Second)
		meta, err := env.rpc.GetMetaData(mCtx, &clouddrivepb.FileRequest{Path: level1Path})
		mCancel()
		if err != nil {
			t.Logf("GetMetaData(%s) -> ERR: %s", level1Path, formatRPCError(err))
		} else {
			t.Logf("GetMetaData(%s) -> %v", level1Path, meta.GetMetadata())
		}

		// GetSearchResults
		env.wait()
		sCtx, sCancel := env.ctx(15 * time.Second)
		stream, err := env.rpc.GetSearchResults(sCtx, &clouddrivepb.SearchRequest{
			Path:         sandbox,
			SearchFor:    "level1",
			ForceRefresh: true,
			FuzzyMatch:   true,
		})
		if err != nil {
			t.Logf("GetSearchResults(%s, 'level1') -> ERR: %s", sandbox, formatRPCError(err))
		} else {
			var found []*clouddrivepb.CloudDriveFile
			for {
				rep, rErr := stream.Recv()
				if rErr == io.EOF {
					break
				}
				if rErr != nil {
					t.Logf("GetSearchResults Recv ERR: %s", formatRPCError(rErr))
					break
				}
				found = append(found, rep.GetSubFiles()...)
			}
			t.Logf("GetSearchResults(%s, 'level1') -> %d 条:", sandbox, len(found))
			for _, f := range found {
				t.Logf("  name=%q fullPath=%q origPath=%q id=%q", f.GetName(), f.GetFullPathName(), f.GetOriginalPath(), f.GetId())
			}
		}
		sCancel()

		// DeleteFile 删除 level1
		env.wait()
		dCtx, dCancel := env.ctx(10 * time.Second)
		delRes, err := env.rpc.DeleteFile(dCtx, &clouddrivepb.FileRequest{Path: level1Path})
		dCancel()
		if err != nil {
			t.Logf("DeleteFile(%s) -> ERR: %s", level1Path, formatRPCError(err))
		} else {
			t.Logf("DeleteFile(%s) -> success=%v msg=%q resultPaths=%v",
				level1Path, delRes.GetSuccess(), delRes.GetErrorMessage(), delRes.GetResultFilePaths())
		}
	})
}

// ============================================================================
// Stage 2: 发送种子链接离线下载（AddOfflineFiles 各种边界）
// ============================================================================

func TestProbe2_OfflineAddAPIs(t *testing.T) {
	env := newProbeEnv(t)
	sandbox, _ := env.createSandbox("offline_add")

	t1 := loadTestTorrent(t, "./testdata/test1.torrent") // Hybrid V1 + V2
	t2 := loadTestTorrent(t, "./testdata/test2.torrent") // V1 only
	pureV1Magnet := "magnet:?xt=urn:btih:" + t1.Hash

	t.Logf("test1(Hybrid): hash=%s magnet=%s", t1.Hash, t1.MagnetURI)
	t.Logf("test2(V1):     hash=%s magnet=%s", t2.Hash, t2.MagnetURI)

	// 注册结束后清理本次提交的离线任务记录
	var addedHashes []string
	defer func() {
		env.cleanupOfflineHashes(addedHashes, false)
	}()

	// 准备两个存在子目录
	subA := path.Join(sandbox, "dirA")
	subB := path.Join(sandbox, "dirB")
	for _, name := range []string{"dirA", "dirB"} {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		res, err := env.rpc.CreateFolder(ctx, &clouddrivepb.CreateFolderRequest{ParentPath: sandbox, FolderName: name})
		cancel()
		if err != nil || !res.GetResult().GetSuccess() {
			t.Fatalf("创建子目录 %s 失败: err=%s msg=%q", name, formatRPCError(err), res.GetResult().GetErrorMessage())
		}
	}

	callAdd := func(label, urls, toFolder string, checkAfter *uint64) {
		env.wait()
		ctx, cancel := env.ctx(20 * time.Second)
		defer cancel()
		res, err := env.rpc.AddOfflineFiles(ctx, &clouddrivepb.AddOfflineFileRequest{
			Urls:                 urls,
			ToFolder:             toFolder,
			CheckFolderAfterSecs: checkAfter,
		})
		if err != nil {
			t.Logf("[%s] toFolder=%q -> ERR: %s", label, toFolder, formatRPCError(err))
			return
		}
		t.Logf("[%s] toFolder=%q -> success=%v msg=%q resultFilePaths=%v",
			label, toFolder, res.GetSuccess(), res.GetErrorMessage(), res.GetResultFilePaths())
	}

	// 2.1 目标目录不存在
	callAdd("2.1_目录不存在", t2.MagnetURI, path.Join(sandbox, "no_such_dir"), nil)

	// 2.2 Hybrid 完整 MagnetURI vs 纯 V1
	callAdd("2.2a_Hybrid完整MagnetURI", t1.MagnetURI, subA, proto.Uint64(5))
	addedHashes = append(addedHashes, t1.Hash)
	callAdd("2.2b_Hybrid精简纯V1", pureV1Magnet, subB, nil)

	// 2.3 V1 磁力 + checkFolderAfterSecs
	callAdd("2.3_V1磁力+checkFolderAfterSecs=5", t2.MagnetURI, subA, proto.Uint64(5))
	addedHashes = append(addedHashes, t2.Hash)

	// 2.4 重复提交同一磁力（同目录 & 换目录）
	callAdd("2.4a_重复提交同目录", t2.MagnetURI, subA, nil)
	callAdd("2.4b_重复提交不同目录", t2.MagnetURI, subB, nil)

	// 2.5 多条磁力换行拼接（测试 urls 批量提交）
	callAdd("2.5_多条换行拼接", pureV1Magnet+"\n"+t2.MagnetURI, subB, nil)

	// 2.6 非法磁力
	callAdd("2.6_非法磁力", "magnet:?xt=urn:btih:invalid_hash_123", subA, nil)
}

// ============================================================================
// Stage 3: 进度查询对比（ListOfflineFilesByPath vs ListAllOfflineFiles）+ 落盘发现 + PushMessage
// ============================================================================

func TestProbe3_ProgressAndDiscoveryAPIs(t *testing.T) {
	env := newProbeEnv(t)
	sandbox, _ := env.createSandbox("progress")

	dlDir := path.Join(sandbox, "dl")
	env.wait()
	cCtx, cCancel := env.ctx(10 * time.Second)
	if res, err := env.rpc.CreateFolder(cCtx, &clouddrivepb.CreateFolderRequest{ParentPath: sandbox, FolderName: "dl"}); err != nil || !res.GetResult().GetSuccess() {
		cCancel()
		t.Fatalf("创建 dl 目录失败: err=%s msg=%q", formatRPCError(err), res.GetResult().GetErrorMessage())
	}
	cCancel()

	// 选择用于测试的磁力
	var targetMagnet, targetHash string
	if custom := strings.TrimSpace(os.Getenv("CD2_TEST_MAGNET")); custom != "" {
		ti, err := ParseTorrentURL(custom)
		if err != nil {
			t.Fatalf("解析 CD2_TEST_MAGNET 失败: %v", err)
		}
		targetMagnet = custom
		targetHash = ti.Hash
	} else {
		ti := loadTestTorrent(t, "./testdata/test2.torrent")
		targetMagnet = ti.MagnetURI
		targetHash = ti.Hash
	}
	t.Logf("测试目标 hash=%s magnet=%s", targetHash, targetMagnet)
	env.cleanupOfflineHashes([]string{targetHash}, false)

	// 可选：在提交前打开 PushMessage 流，观察下载完成期间是否推送 FILE_SYSTEM_CHANGE
	pushCtx, pushCancel := env.ctx(90 * time.Second)
	defer pushCancel()
	var (
		pushMu     sync.Mutex
		pushEvents []string
	)
	if stream, err := env.rpc.PushMessage(pushCtx, &emptypb.Empty{}); err != nil {
		t.Logf("[PushMessage] 订阅失败（可能未开 allow_push_message 权限）: %s", formatRPCError(err))
	} else {
		go func() {
			for {
				msg, err := stream.Recv()
				if err != nil {
					return
				}
				entry := fmt.Sprintf("type=%s", msg.GetMessageType().String())
				if fsc := msg.GetFileSystemChange(); fsc != nil {
					entry += fmt.Sprintf(" change=%s isDir=%v path=%q newPath=%q",
						fsc.GetChangeType().String(), fsc.GetIsDirectory(), fsc.GetPath(), fsc.GetNewPath())
				}
				pushMu.Lock()
				pushEvents = append(pushEvents, entry)
				pushMu.Unlock()
			}
		}()
	}

	// 提交离线任务
	env.wait()
	addCtx, addCancel := env.ctx(20 * time.Second)
	addRes, err := env.rpc.AddOfflineFiles(addCtx, &clouddrivepb.AddOfflineFileRequest{
		Urls:                 targetMagnet,
		ToFolder:             dlDir,
		CheckFolderAfterSecs: proto.Uint64(5),
	})
	addCancel()
	if err != nil {
		t.Fatalf("AddOfflineFiles 失败: %s", formatRPCError(err))
	}
	t.Logf("AddOfflineFiles -> success=%v msg=%q resultPaths=%v",
		addRes.GetSuccess(), addRes.GetErrorMessage(), addRes.GetResultFilePaths())

	// 3.1 正面对比 ListOfflineFilesByPath vs ListAllOfflineFiles
	t.Run("3.1_CompareListOfflineAPIs", func(t *testing.T) {
		for _, p := range []string{env.cloudPath, sandbox, dlDir} {
			for _, force := range []bool{false, true} {
				env.wait()
				ctx, cancel := env.ctx(15 * time.Second)
				res, err := env.rpc.ListOfflineFilesByPath(ctx, &clouddrivepb.FileRequest{
					Path:         p,
					ForceRefresh: proto.Bool(force),
				})
				cancel()
				if err != nil {
					t.Logf("ListOfflineFilesByPath(path=%q, force=%v) -> ERR: %s", p, force, formatRPCError(err))
					continue
				}
				found := false
				for _, f := range res.GetOfflineFiles() {
					if strings.EqualFold(f.GetInfoHash(), targetHash) {
						found = true
						break
					}
				}
				t.Logf("ListOfflineFilesByPath(path=%q, force=%v) -> count=%d status(quota=%d,total=%d) foundTarget=%v",
					p, force, len(res.GetOfflineFiles()),
					res.GetStatus().GetQuota(), res.GetStatus().GetTotal(), found)
			}
		}

		// ListAllOfflineFiles：对比 page=0 / page=1 以及 path=nil / path=dlDir
		pathCases := []*string{nil, proto.String(dlDir)}
		for _, page := range []uint32{0, 1} {
			for _, p := range pathCases {
				env.wait()
				ctx, cancel := env.ctx(15 * time.Second)
				res, err := env.rpc.ListAllOfflineFiles(ctx, &clouddrivepb.OfflineFileListAllRequest{
					CloudName:      env.cloudName,
					CloudAccountId: env.cloudAcctID,
					Page:           page,
					Path:           p,
				})
				cancel()
				pLabel := "<nil>"
				if p != nil {
					pLabel = *p
				}
				if err != nil {
					t.Logf("ListAllOfflineFiles(page=%d, path=%s) -> ERR: %s", page, pLabel, formatRPCError(err))
					continue
				}
				found := false
				for _, f := range res.GetOfflineFiles() {
					if strings.EqualFold(f.GetInfoHash(), targetHash) {
						found = true
						break
					}
				}
				t.Logf("ListAllOfflineFiles(page=%d, path=%s) -> pageNo=%d rowCount=%d pageCount=%d totalCount=%d returned=%d foundTarget=%v",
					page, pLabel, res.GetPageNo(), res.GetPageRowCount(), res.GetPageCount(),
					res.GetTotalCount(), len(res.GetOfflineFiles()), found)
			}
		}
	})

	// 3.2 轮询任务状态并记录完整字段
	pollTimeout := 45 * time.Second
	if s := strings.TrimSpace(os.Getenv("CD2_POLL_TIMEOUT_SECS")); s != "" {
		if sec, err := strconv.Atoi(s); err == nil && sec > 0 {
			pollTimeout = time.Duration(sec) * time.Second
		}
	}

	var matchedTask *clouddrivepb.OfflineFile
	t.Run("3.2_PollTaskStatus", func(t *testing.T) {
		start := time.Now()
		deadline := start.Add(pollTimeout)
		for attempt := 1; time.Now().Before(deadline); attempt++ {
			env.wait()
			ctx, cancel := env.ctx(15 * time.Second)
			res, err := env.rpc.ListAllOfflineFiles(ctx, &clouddrivepb.OfflineFileListAllRequest{
				CloudName:      env.cloudName,
				CloudAccountId: env.cloudAcctID,
				Page:           0,
			})
			cancel()
			if err != nil {
				t.Logf("[poll #%d %.1fs] ListAllOfflineFiles ERR: %s", attempt, time.Since(start).Seconds(), formatRPCError(err))
				time.Sleep(3 * time.Second)
				continue
			}

			var found *clouddrivepb.OfflineFile
			for _, f := range res.GetOfflineFiles() {
				if strings.EqualFold(f.GetInfoHash(), targetHash) {
					found = f
					break
				}
			}
			if found == nil {
				t.Logf("[poll #%d %.1fs] 第 0 页 (%d 条) 暂未找到 hash=%s", attempt, time.Since(start).Seconds(), len(res.GetOfflineFiles()), targetHash)
				time.Sleep(3 * time.Second)
				continue
			}
			matchedTask = found
			t.Logf("[poll #%d %.1fs] %s", attempt, time.Since(start).Seconds(), formatOfflineFile(found))
			if found.GetStatus() == clouddrivepb.OfflineFileStatus_OFFLINE_FINISHED ||
				found.GetStatus() == clouddrivepb.OfflineFileStatus_OFFLINE_ERROR {
				break
			}
			time.Sleep(5 * time.Second)
		}
	})

	// 3.3 落盘文件发现对比（ForceRefresh / CheckExpires / SyncFileChangesFromCloud / FileId 匹配）
	t.Run("3.3_FileDiscovery", func(t *testing.T) {
		// 1) ForceRefresh=false
		subsNoRefresh, err := env.listSubFiles(dlDir, false, nil)
		t.Logf("GetSubFiles(force=false, checkExpires=nil) -> count=%d err=%s", len(subsNoRefresh), formatRPCError(err))

		// 2) ForceRefresh=false, CheckExpires=true
		subsCheckExp, err := env.listSubFiles(dlDir, false, proto.Bool(true))
		t.Logf("GetSubFiles(force=false, checkExpires=true) -> count=%d err=%s", len(subsCheckExp), formatRPCError(err))

		// 3) SyncFileChangesFromCloud
		env.wait()
		syncCtx, syncCancel := env.ctx(15 * time.Second)
		syncStats, syncErr := env.rpc.SyncFileChangesFromCloud(syncCtx, &clouddrivepb.FileRequest{Path: dlDir})
		syncCancel()
		if syncErr != nil {
			t.Logf("SyncFileChangesFromCloud(%s) -> ERR: %s", dlDir, formatRPCError(syncErr))
		} else {
			t.Logf("SyncFileChangesFromCloud(%s) -> create=%d delete=%d rename=%d",
				dlDir, syncStats.GetCreateCount(), syncStats.GetDeleteCount(), syncStats.GetRenameCount())
		}

		// 4) ForceRefresh=true
		subsRefresh, err := env.listSubFiles(dlDir, true, nil)
		t.Logf("GetSubFiles(force=true) -> count=%d err=%s", len(subsRefresh), formatRPCError(err))
		for _, sub := range subsRefresh {
			idMatch := matchedTask != nil && matchedTask.GetFileId() != "" && sub.GetId() == matchedTask.GetFileId()
			nameMatch := matchedTask != nil && sub.GetName() == matchedTask.GetName()
			t.Logf("  entry: name=%q fullPath=%q isDir=%v size=%d id=%q | matchFileId=%v matchName=%v",
				sub.GetName(), sub.GetFullPathName(), sub.GetIsDirectory(), sub.GetSize(), sub.GetId(), idMatch, nameMatch)

			// 如果是目录，展开一层看内部文件
			if sub.GetIsDirectory() {
				children, cErr := env.listSubFiles(sub.GetFullPathName(), true, nil)
				t.Logf("    -> 子目录 %q 内共 %d 项 (err=%s):", sub.GetFullPathName(), len(children), formatRPCError(cErr))
				for _, ch := range children {
					t.Logf("       child: name=%q fullPath=%q isDir=%v size=%d id=%q",
						ch.GetName(), ch.GetFullPathName(), ch.GetIsDirectory(), ch.GetSize(), ch.GetId())
				}
			}
		}

		// 5) FindFileByPath 直接拼 dlDir + OfflineFile.Name
		if matchedTask != nil && matchedTask.GetName() != "" {
			guessPath := path.Join(dlDir, matchedTask.GetName())
			env.wait()
			fCtx, fCancel := env.ctx(10 * time.Second)
			ff, fErr := env.rpc.FindFileByPath(fCtx, &clouddrivepb.FindFileByPathRequest{Path: guessPath})
			fCancel()
			if fErr != nil {
				t.Logf("FindFileByPath(%q) -> ERR: %s", guessPath, formatRPCError(fErr))
			} else {
				t.Logf("FindFileByPath(%q) -> OK: id=%q isDir=%v fullPath=%q",
					guessPath, ff.GetId(), ff.GetIsDirectory(), ff.GetFullPathName())
			}
		}
	})

	// 输出期间收到的 PushMessage 摘要
	pushCancel()
	pushMu.Lock()
	t.Logf("[PushMessage] 期间共收到 %d 条事件（最多打印前 10 条）:", len(pushEvents))
	for i := 0; i < len(pushEvents) && i < 10; i++ {
		t.Logf("  push[%d]: %s", i, pushEvents[i])
	}
	pushMu.Unlock()
}

// ============================================================================
// Stage 4: 重命名（单改/批量改）、移动、冲突策略与删除对比
// ============================================================================

func TestProbe4_RenameAndMoveAPIs(t *testing.T) {
	env := newProbeEnv(t)
	sandbox, _ := env.createSandbox("rename_move")

	srcDir := path.Join(sandbox, "src")
	dstDir := path.Join(sandbox, "dst")
	for _, name := range []string{"src", "dst"} {
		env.wait()
		ctx, cancel := env.ctx(10 * time.Second)
		res, err := env.rpc.CreateFolder(ctx, &clouddrivepb.CreateFolderRequest{ParentPath: sandbox, FolderName: name})
		cancel()
		if err != nil || !res.GetResult().GetSuccess() {
			t.Fatalf("创建 %s 失败: err=%s msg=%q", name, formatRPCError(err), res.GetResult().GetErrorMessage())
		}
	}

	// 快速创建测试文件
	f1 := env.createSmallFile(srcDir, "ep01.txt", "episode 01 content")
	f2 := env.createSmallFile(srcDir, "ep02.txt", "episode 02 content")
	f3 := env.createSmallFile(srcDir, "ep03.txt", "episode 03 content")

	// 等待小文件上传完成出现在云盘目录中
	waitVisible := func(dir string, expectCount int) {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			subs, err := env.listSubFiles(dir, true, nil)
			if err == nil && len(subs) >= expectCount {
				return
			}
			time.Sleep(2 * time.Second)
		}
		t.Logf("[warn] 等待 %s 出现 %d 个文件超时，继续执行", dir, expectCount)
	}
	waitVisible(srcDir, 3)

	// 4.1 RenameFile：正常改名 + 缓存即时性 + 同名冲突
	f1Renamed := path.Join(srcDir, "ep01_renamed.txt")
	t.Run("4.1_RenameFile", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(15 * time.Second)
		res, err := env.rpc.RenameFile(ctx, &clouddrivepb.RenameFileRequest{
			TheFilePath: f1,
			NewName:     "ep01_renamed.txt",
		})
		cancel()
		t.Logf("[正常改名] %s -> ep01_renamed.txt | err=%s success=%v msg=%q resultPaths=%v",
			f1, formatRPCError(err), res.GetSuccess(), res.GetErrorMessage(), res.GetResultFilePaths())

		// 改名后立刻不刷缓存查一次，看 CD2 是否自动更新本地目录缓存
		subs, lErr := env.listSubFiles(srcDir, false, nil)
		names := make([]string, 0, len(subs))
		for _, s := range subs {
			names = append(names, s.GetName())
		}
		t.Logf("[改名后 GetSubFiles(force=false)] err=%s names=%v", formatRPCError(lErr), names)

		// 同名冲突：把 ep02.txt 改名为已存在的 ep01_renamed.txt
		env.wait()
		cCtx, cCancel := env.ctx(15 * time.Second)
		cRes, cErr := env.rpc.RenameFile(cCtx, &clouddrivepb.RenameFileRequest{
			TheFilePath: f2,
			NewName:     "ep01_renamed.txt",
		})
		cCancel()
		t.Logf("[同名冲突] %s -> ep01_renamed.txt | err=%s success=%v msg=%q resultPaths=%v",
			f2, formatRPCError(cErr), cRes.GetSuccess(), cRes.GetErrorMessage(), cRes.GetResultFilePaths())
	})

	// 4.2 RenameFiles：批量改名 + 部分失败行为
	f2Batch := path.Join(srcDir, "ep02_batch.txt")
	f3Batch := path.Join(srcDir, "ep03_batch.txt")
	t.Run("4.2_RenameFiles_Batch", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(15 * time.Second)
		res, err := env.rpc.RenameFiles(ctx, &clouddrivepb.RenameFilesRequest{
			RenameFiles: []*clouddrivepb.RenameFileRequest{
				{TheFilePath: f2, NewName: "ep02_batch.txt"},
				{TheFilePath: f3, NewName: "ep03_batch.txt"},
			},
		})
		cancel()
		t.Logf("[批量改名-全有效] err=%s success=%v msg=%q resultPaths=%v",
			formatRPCError(err), res.GetSuccess(), res.GetErrorMessage(), res.GetResultFilePaths())

		// 部分失败：1 个有效 + 1 个不存在
		env.wait()
		pCtx, pCancel := env.ctx(15 * time.Second)
		pRes, pErr := env.rpc.RenameFiles(pCtx, &clouddrivepb.RenameFilesRequest{
			RenameFiles: []*clouddrivepb.RenameFileRequest{
				{TheFilePath: f2Batch, NewName: "ep02_partial.txt"},
				{TheFilePath: path.Join(srcDir, "no_such_file.txt"), NewName: "ghost.txt"},
			},
		})
		pCancel()
		t.Logf("[批量改名-部分不存在] err=%s success=%v msg=%q resultPaths=%v",
			formatRPCError(pErr), pRes.GetSuccess(), pRes.GetErrorMessage(), pRes.GetResultFilePaths())

		subs, _ := env.listSubFiles(srcDir, true, nil)
		names := make([]string, 0, len(subs))
		for _, s := range subs {
			names = append(names, s.GetName())
		}
		t.Logf("[批量部分失败后 src 实际文件] %v", names)
	})

	// 4.3 MoveFile：目标不存在 + 正常移动 + ConflictPolicy (Overwrite / Rename / Skip)
	t.Run("4.3_MoveFile_And_ConflictPolicies", func(t *testing.T) {
		// 目标目录不存在
		env.wait()
		mCtx, mCancel := env.ctx(15 * time.Second)
		mRes, mErr := env.rpc.MoveFile(mCtx, &clouddrivepb.MoveFileRequest{
			TheFilePaths: []string{f1Renamed},
			DestPath:     path.Join(sandbox, "dst_not_exist"),
		})
		mCancel()
		t.Logf("[Move-目标不存在] err=%s success=%v msg=%q", formatRPCError(mErr), mRes.GetSuccess(), mRes.GetErrorMessage())

		// 正常移动 f1Renamed -> dstDir
		env.wait()
		okCtx, okCancel := env.ctx(15 * time.Second)
		okRes, okErr := env.rpc.MoveFile(okCtx, &clouddrivepb.MoveFileRequest{
			TheFilePaths: []string{f1Renamed},
			DestPath:     dstDir,
		})
		okCancel()
		t.Logf("[Move-正常移动] err=%s success=%v msg=%q resultPaths=%v",
			formatRPCError(okErr), okRes.GetSuccess(), okRes.GetErrorMessage(), okRes.GetResultFilePaths())

		// 检查 GetMergeTasks（确认同盘 Move 是否产生异步 merge 任务）
		env.wait()
		mtCtx, mtCancel := env.ctx(10 * time.Second)
		mtRes, mtErr := env.rpc.GetMergeTasks(mtCtx, &emptypb.Empty{})
		mtCancel()
		t.Logf("[GetMergeTasks] err=%s count=%d", formatRPCError(mtErr), len(mtRes.GetMergeTasks()))

		// 依次测试 3 种 ConflictPolicy：在 src 再建同名文件 ep01_renamed.txt 移向已有同名的 dstDir
		policies := []clouddrivepb.MoveFileRequest_ConflictPolicy{
			clouddrivepb.MoveFileRequest_Skip,
			clouddrivepb.MoveFileRequest_Rename,
			clouddrivepb.MoveFileRequest_Overwrite,
		}
		for _, pol := range policies {
			dupFile := env.createSmallFile(srcDir, "ep01_renamed.txt", "conflict content for "+pol.String())
			waitVisible(srcDir, 1)

			env.wait()
			pCtx, pCancel := env.ctx(15 * time.Second)
			pRes, pErr := env.rpc.MoveFile(pCtx, &clouddrivepb.MoveFileRequest{
				TheFilePaths:   []string{dupFile},
				DestPath:       dstDir,
				ConflictPolicy: pol.Enum(),
			})
			pCancel()

			dstSubs, _ := env.listSubFiles(dstDir, true, nil)
			dstNames := make([]string, 0, len(dstSubs))
			for _, s := range dstSubs {
				dstNames = append(dstNames, fmt.Sprintf("%s(%dB)", s.GetName(), s.GetSize()))
			}
			t.Logf("[Move-ConflictPolicy=%s] err=%s success=%v msg=%q | dst现有=%v",
				pol.String(), formatRPCError(pErr), pRes.GetSuccess(), pRes.GetErrorMessage(), dstNames)

			// 如果 Skip 导致源文件仍留在 src，先清掉以免影响下一轮
			if pol == clouddrivepb.MoveFileRequest_Skip {
				env.wait()
				dCtx, dCancel := env.ctx(10 * time.Second)
				_, _ = env.rpc.DeleteFile(dCtx, &clouddrivepb.FileRequest{Path: dupFile})
				dCancel()
			}
		}
	})

	// 4.4 DeleteFiles 批量删除验证
	t.Run("4.4_DeleteFiles_Batch", func(t *testing.T) {
		env.wait()
		ctx, cancel := env.ctx(15 * time.Second)
		res, err := env.rpc.DeleteFiles(ctx, &clouddrivepb.MultiFileRequest{
			Path: []string{f3Batch},
		})
		cancel()
		t.Logf("[DeleteFiles(%s)] err=%s success=%v msg=%q",
			f3Batch, formatRPCError(err), res.GetSuccess(), res.GetErrorMessage())
	})
}

// ============================================================================
// Stage 5: 真实端到端验证改写后的 CloudDriveDownloader
// 流程: Init -> Check -> Add(不存在的多级子目录) -> 轮询 ListTorrents ->
//       ListFiles -> RenameFiles -> Move(不存在的目标目录) -> Delete -> 清理沙箱
// ============================================================================

func TestProbe5_CloudDriveDownloaderE2E(t *testing.T) {
	env := newProbeEnv(t)
	sandbox, _ := env.createSandbox("e2e")

	dl := NewCloudDriveDownloader()
	if err := dl.Init(&conf.DownloaderConfig{
		Type:     "clouddrive2",
		Host:     env.host,
		Token:    env.token,
		SavePath: sandbox,
	}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}

	ctx := context.Background()

	// 1. Check 启动校验（验证不依赖 Get Cloud APIs 也能通过）
	if err := dl.Check(ctx); err != nil {
		t.Fatalf("Check 失败: %v", err)
	}
	t.Logf("[1. Check] 通过: savePath=%s cloudName=%s cloudAcctID=%s", dl.savePath, dl.cloudName, dl.cloudAcctID)

	// 2. Add 发送种子到不存在的多级相对子目录（验证自动 CreateFolder + AddOfflineFiles）
	ti := loadTestTorrent(t, "./testdata/test2.torrent")
	hash, err := dl.Add(ctx, ti, "SPY x FAMILY/Season 3")
	if err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	if hash == "" {
		t.Fatalf("Add 返回空 hash")
	}
	t.Logf("[2. Add] 成功: hash=%s", hash)

	// 兜底确保离线任务记录在测试结束后清理
	t.Cleanup(func() {
		if env.keepData {
			return
		}
		_ = dl.Delete(context.Background(), []string{hash})
	})

	// 3. 轮询 ListTorrents 确认任务入列并等待下载完成
	var (
		trueHash string
		info     *TorrentDownloadInfo
	)
	deadline := time.Now().Add(45 * time.Second)
	for attempt := 1; time.Now().Before(deadline); attempt++ {
		torrents, err := dl.ListTorrents(ctx)
		if err != nil {
			t.Fatalf("ListTorrents 第 %d 次失败: %v", attempt, err)
		}
		info = nil
		for _, item := range torrents {
			if strings.EqualFold(item.Hash, hash) {
				info = item
				trueHash = item.Hash
				break
			}
		}
		if info == nil {
			t.Logf("[3. ListTorrents #%d] 尚未查到 hash=%s（列表共 %d 项）", attempt, hash, len(torrents))
			time.Sleep(2 * time.Second)
			continue
		}
		t.Logf("[3. ListTorrents #%d] hash=%s status=%d eta=%d savePath=%s",
			attempt, info.Hash, info.Status, info.ETA, info.SavePath)
		if info.Status == DownloadStatusError {
			t.Fatalf("离线任务失败: %+v", info)
		}
		if info.Status == DownloadStatusCompleted {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if info == nil || info.Status != DownloadStatusCompleted {
		t.Fatalf("轮询超时，任务未完成")
	}

	// 5. ListFiles 获取落盘文件列表（不做未确认的延迟轮询，有问题直接暴露）
	ref := TorrentRef{
		Hash:     trueHash,
		SavePath: "SPY x FAMILY/Season 3",
	}
	files, err := dl.ListFiles(ctx, ref)
	if err != nil {
		t.Fatalf("ListFiles 失败: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("ListFiles 未找到落盘文件")
	}
	t.Logf("[5. ListFiles] 找到 %d 个文件: %+v", len(files), files)

	// 6. RenameFiles 重命名视频文件（115open 单文件外壳目录应自动拍平到季目录并清理空外壳）
	oldPath := files[0].Key
	oldDir := path.Dir(oldPath)
	targetDir := path.Join(dl.savePath, "SPY x FAMILY/Season 3")
	newFileName := "SPY x FAMILY S03E41.mkv"
	if err := dl.RenameFiles(ctx, ref, []RenamePlan{
		{Key: files[0].Key, NewName: newFileName},
	}); err != nil {
		t.Fatalf("RenameFiles(%s -> %s) 失败: %v", oldPath, newFileName, err)
	}
	renamedPath := path.Join(targetDir, newFileName)
	t.Logf("[6. RenameFiles] 成功: %s -> %s", oldPath, renamedPath)

	findByPath := func(p string) (*clouddrivepb.CloudDriveFile, error) {
		env.wait()
		fCtx, fCancel := env.ctx(10 * time.Second)
		defer fCancel()
		return env.rpc.FindFileByPath(fCtx, &clouddrivepb.FindFileByPathRequest{Path: p})
	}

	// 验证改名并拍平后的文件确实存在
	f, err := findByPath(renamedPath)
	if err != nil {
		t.Fatalf("改名后 FindFileByPath(%s) 失败: %v", renamedPath, err)
	}
	t.Logf("[6. Verify] FindFileByPath 命中: fullPath=%s size=%d", f.GetFullPathName(), f.GetSize())

	// 若原本在 115 外壳目录下，验证空外壳目录已清理
	if oldDir != targetDir {
		if _, err := findByPath(oldDir); status.Code(err) != codes.NotFound {
			t.Errorf("预期空外壳目录 %s 已被清理（NotFound），实际 err=%v", oldDir, err)
		}
	}

	// 7. Move 移动到不存在的目标媒体子目录（验证自动建目录 + MoveFile）
	mediaDest := path.Join(sandbox, "Media/SPY x FAMILY/Season 3")
	if err := dl.Move(ctx, []string{renamedPath}, mediaDest); err != nil {
		t.Fatalf("Move(%s -> %s) 失败: %v", renamedPath, mediaDest, err)
	}
	movedPath := path.Join(mediaDest, newFileName)
	mf, err := findByPath(movedPath)
	if err != nil {
		t.Fatalf("移动后 FindFileByPath(%s) 失败: %v", movedPath, err)
	}
	t.Logf("[7. Move] 成功: fullPath=%s size=%d", mf.GetFullPathName(), mf.GetSize())
}
