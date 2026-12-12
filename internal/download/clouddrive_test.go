package download

import (
	"context"
	"net"
	"path"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/download/clouddrivepb"
)

type recordedRename struct {
	oldPath string
	newName string
}

type recordedMove struct {
	paths []string
	dest  string
}

type stubCloudDriveRenameRPC struct {
	clouddrivepb.CloudDriveFileSrvClient

	renames     []recordedRename
	moves       []recordedMove
	deletes     []string
	propCounts  map[string][2]int64 // path -> [files, folders]
	renameErrAt map[string]error    // oldPath -> error
	propErr     error
	deleteErr   error
}

func (s *stubCloudDriveRenameRPC) RenameFile(ctx context.Context, in *clouddrivepb.RenameFileRequest, _ ...grpc.CallOption) (*clouddrivepb.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if err := s.renameErrAt[in.GetTheFilePath()]; err != nil {
		return nil, err
	}
	s.renames = append(s.renames, recordedRename{
		oldPath: in.GetTheFilePath(),
		newName: in.GetNewName(),
	})
	newFull := path.Join(path.Dir(in.GetTheFilePath()), in.GetNewName())
	return &clouddrivepb.FileOperationResult{
		Success:         true,
		ResultFilePaths: []string{newFull},
	}, nil
}

func (s *stubCloudDriveRenameRPC) MoveFile(ctx context.Context, in *clouddrivepb.MoveFileRequest, _ ...grpc.CallOption) (*clouddrivepb.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.moves = append(s.moves, recordedMove{
		paths: append([]string(nil), in.GetTheFilePaths()...),
		dest:  in.GetDestPath(),
	})
	return &clouddrivepb.FileOperationResult{Success: true}, nil
}

func (s *stubCloudDriveRenameRPC) GetFileDetailProperties(ctx context.Context, in *clouddrivepb.FileRequest, _ ...grpc.CallOption) (*clouddrivepb.FileDetailProperties, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.propErr != nil {
		return nil, s.propErr
	}
	c := s.propCounts[in.GetPath()]
	return &clouddrivepb.FileDetailProperties{
		TotalFileCount:   c[0],
		TotalFolderCount: c[1],
	}, nil
}

func (s *stubCloudDriveRenameRPC) DeleteFile(ctx context.Context, in *clouddrivepb.FileRequest, _ ...grpc.CallOption) (*clouddrivepb.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.deleteErr != nil {
		return nil, s.deleteErr
	}
	s.deletes = append(s.deletes, in.GetPath())
	return &clouddrivepb.FileOperationResult{Success: true}, nil
}

func newStubCloudDrive(rpc *stubCloudDriveRenameRPC) *CloudDriveDownloader {
	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.savePath = "/115open/Bangumi"
	dl.cloudName = "115open"
	dl.cloudAcctID = "uid-1"
	return dl
}

// testGRPCCloudDriveServer 通过内存 bufconn 提供真实 gRPC 服务端，用于验证
// WithDefaultServiceConfig 超时与 Unary/Stream Interceptor（鉴权、限速）的端到端行为。
type testGRPCCloudDriveServer struct {
	clouddrivepb.UnimplementedCloudDriveFileSrvServer

	mu         sync.Mutex
	unaryAuth  string
	streamAuth string
}

func (s *testGRPCCloudDriveServer) FindFileByPath(ctx context.Context, in *clouddrivepb.FindFileByPathRequest) (*clouddrivepb.CloudDriveFile, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get("authorization"); len(vals) > 0 {
			s.mu.Lock()
			s.unaryAuth = vals[0]
			s.mu.Unlock()
		}
	}
	return &clouddrivepb.CloudDriveFile{
		FullPathName:       in.GetPath(),
		IsDirectory:        true,
		CanOfflineDownload: true,
		CloudAPI: &clouddrivepb.CloudAPI{
			Name:     "115open",
			UserName: "uid-1",
		},
	}, nil
}

func (s *testGRPCCloudDriveServer) ListAllOfflineFiles(ctx context.Context, _ *clouddrivepb.OfflineFileListAllRequest) (*clouddrivepb.OfflineFileListAllResult, error) {
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func (s *testGRPCCloudDriveServer) GetSubFiles(_ *clouddrivepb.ListSubFileRequest, stream clouddrivepb.CloudDriveFileSrv_GetSubFilesServer) error {
	if md, ok := metadata.FromIncomingContext(stream.Context()); ok {
		if vals := md.Get("authorization"); len(vals) > 0 {
			s.mu.Lock()
			s.streamAuth = vals[0]
			s.mu.Unlock()
		}
	}
	<-stream.Context().Done()
	return status.FromContextError(stream.Context().Err()).Err()
}

func TestCloudDriveDownloader_RPCTimeoutAndInterceptor(t *testing.T) {
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	backend := &testGRPCCloudDriveServer{}
	clouddrivepb.RegisterCloudDriveFileSrvServer(srv, backend)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	dl := NewCloudDriveDownloader()
	dl.token = "secret-token"
	dl.savePath = "/115open/Bangumi"
	dl.rpcTimeout = 50 * time.Millisecond
	dl.limiter = rate.NewLimiter(rate.Inf, 1)

	opts := append(
		dl.dialOptions(grpc.WithTransportCredentials(insecure.NewCredentials())),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	conn, err := grpc.NewClient("passthrough:///bufnet", opts...)
	if err != nil {
		t.Fatalf("grpc.NewClient error: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	dl.conn = conn
	dl.rpc = clouddrivepb.NewCloudDriveFileSrvClient(conn)

	// 1. Unary interceptor 注入 Bearer token，Check 正常通过
	if err := dl.Check(context.Background()); err != nil {
		t.Fatalf("Check error: %v", err)
	}
	backend.mu.Lock()
	gotUnaryAuth := backend.unaryAuth
	backend.mu.Unlock()
	if gotUnaryAuth != "Bearer secret-token" {
		t.Fatalf("unary authorization = %q, want %q", gotUnaryAuth, "Bearer secret-token")
	}

	// 2. 调用方 ctx 未取消，Unary RPC 触发 DefaultServiceConfig 单次超时应标记为可重试
	_, err = dl.ListTorrents(context.Background())
	if err == nil {
		t.Fatal("expected unary timeout error")
	}
	if !apperrors.IsRetryable(err) {
		t.Fatalf("expected retryable error on unary per-RPC timeout, got: %v", err)
	}

	// 3. Stream RPC 同样由 StreamInterceptor 注入 token 且受 DefaultServiceConfig 超时保护
	_, err = dl.listSubFiles(context.Background(), "/115open/Bangumi", true)
	if err == nil {
		t.Fatal("expected stream timeout error")
	}
	if !apperrors.IsRetryable(err) {
		t.Fatalf("expected retryable error on stream per-RPC timeout, got: %v", err)
	}
	backend.mu.Lock()
	gotStreamAuth := backend.streamAuth
	backend.mu.Unlock()
	if gotStreamAuth != "Bearer secret-token" {
		t.Fatalf("stream authorization = %q, want %q", gotStreamAuth, "Bearer secret-token")
	}

	// 4. 若是调用方主动取消 ctx，则不可重试
	callerCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = dl.ListTorrents(callerCtx)
	if err == nil {
		t.Fatal("expected canceled error")
	}
	if apperrors.IsRetryable(err) {
		t.Fatalf("caller cancellation should not be retryable: %v", err)
	}
}

func TestCloudDriveDownloader_RenameFilesFlattens115WrapperAndCleansEmptyDir(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propCounts: map[string][2]int64{
			"/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv": {0, 0},
		},
	}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
		SavePath: "败犬女主太多了/Season 1",
	}

	oldPath := "/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv/[ANi] 败犬女主太多了 - 01.mkv"
	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: oldPath, NewName: "败犬女主太多了 S01E01.mkv"},
	}); err != nil {
		t.Fatalf("RenameFiles error: %v", err)
	}

	if len(rpc.renames) != 1 || rpc.renames[0].oldPath != oldPath || rpc.renames[0].newName != "败犬女主太多了 S01E01.mkv" {
		t.Fatalf("renames = %+v", rpc.renames)
	}
	wantMoved := "/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv/败犬女主太多了 S01E01.mkv"
	if len(rpc.moves) != 1 || len(rpc.moves[0].paths) != 1 || rpc.moves[0].paths[0] != wantMoved || rpc.moves[0].dest != "/115open/Bangumi/败犬女主太多了/Season 1" {
		t.Fatalf("moves = %+v", rpc.moves)
	}
	if len(rpc.deletes) != 1 || rpc.deletes[0] != "/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv" {
		t.Fatalf("deletes = %+v, want wrapper dir deleted", rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameFilesBatchMovesOnceAndDeletesTopWrapper(t *testing.T) {
	// 嵌套子目录移空后，最外层外壳目录 TotalFileCount==0（即使仍有空子目录 folders==2）即可一次删掉
	rpc := &stubCloudDriveRenameRPC{
		propCounts: map[string][2]int64{
			"/115open/Bangumi/合集番/Season 1/[Sub] 合集": {0, 2},
		},
	}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "batchhash",
		SavePath: "合集番/Season 1",
	}

	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: "/115open/Bangumi/合集番/Season 1/[Sub] 合集/CD1/ep01.mkv", NewName: "合集番 S01E01.mkv"},
		{Key: "/115open/Bangumi/合集番/Season 1/[Sub] 合集/CD2/ep02.mkv", NewName: "合集番 S01E02.mkv"},
	}); err != nil {
		t.Fatalf("RenameFiles error: %v", err)
	}
	// 批量移动只发起一次 MoveFile RPC
	if len(rpc.moves) != 1 || len(rpc.moves[0].paths) != 2 || rpc.moves[0].dest != "/115open/Bangumi/合集番/Season 1" {
		t.Fatalf("moves = %+v, want single batch move of 2 files", rpc.moves)
	}
	// 直接删除最外层外壳目录一次即可
	if len(rpc.deletes) != 1 || rpc.deletes[0] != "/115open/Bangumi/合集番/Season 1/[Sub] 合集" {
		t.Fatalf("deletes = %v, want single delete of top wrapper dir", rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameFilesKeepsNonEmptyBatchFolder(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propCounts: map[string][2]int64{
			"/115open/Bangumi/合集番/Season 1/[Sub] 合集 [01-12]": {1, 0}, // 例如仍残留 0.5 特别篇
		},
	}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "batchhash",
		SavePath: "合集番/Season 1",
	}

	oldPath := "/115open/Bangumi/合集番/Season 1/[Sub] 合集 [01-12]/ep01.mkv"
	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: oldPath, NewName: "合集番 S01E01.mkv"},
	}); err != nil {
		t.Fatalf("RenameFiles error: %v", err)
	}
	if len(rpc.moves) != 1 {
		t.Fatalf("expected 1 move, got %+v", rpc.moves)
	}
	if len(rpc.deletes) != 0 {
		t.Fatalf("non-empty batch dir should not be deleted, got deletes=%v", rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameFilesSkipsAlreadyRenamedInTargetDir(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "samehash",
		SavePath: "败犬女主太多了/Season 1",
	}

	oldPath := "/115open/Bangumi/败犬女主太多了/Season 1/败犬女主太多了 S01E01.mkv"
	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: oldPath, NewName: "败犬女主太多了 S01E01.mkv"},
	}); err != nil {
		t.Fatalf("RenameFiles error: %v", err)
	}
	if len(rpc.renames) != 0 || len(rpc.moves) != 0 || len(rpc.deletes) != 0 {
		t.Fatalf("expected no RPC calls for already-renamed file, got renames=%+v moves=%+v deletes=%+v",
			rpc.renames, rpc.moves, rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameFilesRequiresSavePath(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{}
	dl := newStubCloudDrive(rpc)

	err := dl.RenameFiles(context.Background(), TorrentRef{Hash: "any"}, []RenamePlan{
		{Key: "/115open/Bangumi/Anime/Season 1/raw.mkv", NewName: "Anime S01E01.mkv"},
	})
	if err == nil || apperrors.IsRetryable(err) {
		t.Fatalf("expected non-retryable error when SavePath is empty, got: %v", err)
	}
	if len(rpc.renames) != 0 || len(rpc.moves) != 0 {
		t.Fatalf("should not issue RPCs when SavePath is empty, got renames=%+v moves=%+v", rpc.renames, rpc.moves)
	}
}

func TestCloudDriveDownloader_RenameFilesPartialFailureRetryIdempotent(t *testing.T) {
	// 合集第 2 集改名超时后不触发 MoveFile；下轮重试跳过已改名的第 1 集，改完第 2 集后一起 MoveFile
	ep1 := "/115open/Bangumi/合集番/Season 1/wrapper/ep01.mkv"
	ep2 := "/115open/Bangumi/合集番/Season 1/wrapper/ep02.mkv"
	rpc := &stubCloudDriveRenameRPC{
		renameErrAt: map[string]error{
			ep2: status.Error(codes.DeadlineExceeded, "timeout"),
		},
	}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "retryhash",
		SavePath: "合集番/Season 1",
	}

	err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: ep1, NewName: "合集番 S01E01.mkv"},
		{Key: ep2, NewName: "合集番 S01E02.mkv"},
	})
	if err == nil || !apperrors.IsRetryable(err) {
		t.Fatalf("expected retryable error, got: %v", err)
	}
	if len(rpc.moves) != 0 {
		t.Fatalf("MoveFile should not be called when stage 1 failed, got %+v", rpc.moves)
	}

	delete(rpc.renameErrAt, ep2)
	rpc.renames = nil
	ep1Renamed := "/115open/Bangumi/合集番/Season 1/wrapper/合集番 S01E01.mkv"
	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: ep1Renamed, NewName: "合集番 S01E01.mkv"},
		{Key: ep2, NewName: "合集番 S01E02.mkv"},
	}); err != nil {
		t.Fatalf("retry RenameFiles error: %v", err)
	}
	if len(rpc.renames) != 1 || rpc.renames[0].oldPath != ep2 {
		t.Fatalf("retry should only call RenameFile for ep2, got %+v", rpc.renames)
	}
	if len(rpc.moves) != 1 || len(rpc.moves[0].paths) != 2 {
		t.Fatalf("retry should move both files in one RPC, got %+v", rpc.moves)
	}
}

func TestCloudDriveDownloader_RenameFilesIgnoresCleanupPermissionError(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propErr: status.Error(codes.PermissionDenied, "view properties permission required"),
	}
	dl := newStubCloudDrive(rpc)
	ref := TorrentRef{
		Hash:     "noperm",
		SavePath: "Anime/Season 1",
	}

	oldPath := "/115open/Bangumi/Anime/Season 1/wrapper/raw.mkv"
	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: oldPath, NewName: "Anime S01E01.mkv"},
	}); err != nil {
		t.Fatalf("cleanup permission error should not fail RenameFiles, got: %v", err)
	}
	if len(rpc.renames) != 1 || len(rpc.moves) != 1 {
		t.Fatalf("expected rename and move to complete, got renames=%+v moves=%+v", rpc.renames, rpc.moves)
	}
}

type stubCloudDriveCheckRPC struct {
	clouddrivepb.CloudDriveFileSrvClient

	mu               sync.Mutex
	file             *clouddrivepb.CloudDriveFile
	findErr          error
	cfgHits          int
	createFolderHits int
}

func (s *stubCloudDriveCheckRPC) FindFileByPath(_ context.Context, _ *clouddrivepb.FindFileByPathRequest, _ ...grpc.CallOption) (*clouddrivepb.CloudDriveFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.findErr != nil {
		return nil, s.findErr
	}
	return s.file, nil
}

func (s *stubCloudDriveCheckRPC) CreateFolder(_ context.Context, _ *clouddrivepb.CreateFolderRequest, _ ...grpc.CallOption) (*clouddrivepb.CreateFolderResult, error) {
	s.mu.Lock()
	s.createFolderHits++
	s.mu.Unlock()
	return &clouddrivepb.CreateFolderResult{
		Result: &clouddrivepb.FileOperationResult{Success: true},
	}, nil
}

func (s *stubCloudDriveCheckRPC) GetCloudAPIConfig(_ context.Context, _ *clouddrivepb.GetCloudAPIConfigRequest, _ ...grpc.CallOption) (*clouddrivepb.CloudAPIConfig, error) {
	s.mu.Lock()
	s.cfgHits++
	s.mu.Unlock()
	return &clouddrivepb.CloudAPIConfig{MaxQueriesPerSecond: 5}, nil
}

func TestCloudDriveDownloader_CheckInitializesOnceAndIsReadOnlyAfterwards(t *testing.T) {
	rpc := &stubCloudDriveCheckRPC{
		file: &clouddrivepb.CloudDriveFile{
			FullPathName:       "/115open/Bangumi",
			IsDirectory:        true,
			CanOfflineDownload: true,
			CloudAPI: &clouddrivepb.CloudAPI{
				Name:     "115open",
				UserName: "uid-1",
			},
		},
	}

	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.token = "valid-token"
	dl.savePath = "/115open/Bangumi"

	// 1. 首次 Check 固化 savePath / cloudName / cloudAcctID / limiter
	if err := dl.Check(context.Background()); err != nil {
		t.Fatalf("first Check error: %v", err)
	}
	if dl.cloudName != "115open" || dl.cloudAcctID != "uid-1" || dl.limiter == nil || dl.limiter.Limit() != rate.Limit(5) {
		t.Fatalf("unexpected initialized state: cloudName=%q cloudAcctID=%q limiter=%v", dl.cloudName, dl.cloudAcctID, dl.limiter)
	}
	if rpc.cfgHits != 1 {
		t.Fatalf("GetCloudAPIConfig hits = %d, want 1", rpc.cfgHits)
	}

	// 2. 运行期并发再次 Check 与 resolvePath，应只读不改写字段且无 data race
	rpc.mu.Lock()
	rpc.file = &clouddrivepb.CloudDriveFile{
		FullPathName:       "/115open/Changed",
		IsDirectory:        true,
		CanOfflineDownload: true,
		CloudAPI: &clouddrivepb.CloudAPI{
			Name:     "other",
			UserName: "uid-2",
		},
	}
	rpc.mu.Unlock()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_ = dl.Check(context.Background())
		})
		wg.Go(func() {
			if got := dl.resolvePath("Anime/S1"); got != "/115open/Bangumi/Anime/S1" {
				t.Errorf("resolvePath = %q, want /115open/Bangumi/Anime/S1", got)
			}
		})
	}
	wg.Wait()

	if dl.savePath != "/115open/Bangumi" || dl.cloudName != "115open" || dl.cloudAcctID != "uid-1" {
		t.Fatalf("subsequent Check mutated initialized fields: savePath=%q cloudName=%q cloudAcctID=%q", dl.savePath, dl.cloudName, dl.cloudAcctID)
	}
	if rpc.cfgHits != 1 {
		t.Fatalf("subsequent Check should not re-fetch GetCloudAPIConfig, hits = %d", rpc.cfgHits)
	}
}

func TestCloudDriveDownloader_CheckRequiresExistingSavePath(t *testing.T) {
	rpc := &stubCloudDriveCheckRPC{
		findErr: status.Error(codes.NotFound, "path not found"),
	}

	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.token = "valid-token"
	dl.savePath = "/115open/Bangumi"

	err := dl.Check(context.Background())
	if err == nil {
		t.Fatal("expected error when SavePath does not exist")
	}
	if apperrors.IsRetryable(err) {
		t.Fatalf("missing SavePath should not be retryable: %v", err)
	}
	if rpc.createFolderHits != 0 {
		t.Fatalf("Check must not auto-create SavePath, CreateFolder hits = %d", rpc.createFolderHits)
	}
}

func TestCloudDriveDownloader_ListFilesReturnsErrorWhenMissing(t *testing.T) {
	rpc := &fakeCloudDriveRPC{
		subReplies: map[string][]*clouddrivepb.SubFilesReply{
			"/115open/Bangumi/TestAnime/Season 1": {
				{SubFiles: nil},
			},
		},
	}
	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.savePath = "/115open/Bangumi"
	dl.cloudName = "115open"
	dl.cloudAcctID = "uid-1"
	dl.offlineMeta["missinghash"] = cloudDriveOfflineMeta{
		fileID: "fid-missing",
		name:   "[ANi] Missing - 01.mkv",
	}

	files, err := dl.ListFiles(context.Background(), TorrentRef{
		Hash:     "missinghash",
		SavePath: "TestAnime/Season 1",
	})
	if err == nil {
		t.Fatalf("expected error when downloaded entry is missing, got files=%v", files)
	}
	if apperrors.IsRetryable(err) {
		t.Fatalf("missing entry should not be retryable: %v", err)
	}
}
