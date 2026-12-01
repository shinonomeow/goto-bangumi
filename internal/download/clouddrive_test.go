package download

import (
	"context"
	"path"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clouddrive "goto-bangumi/gen"
	"goto-bangumi/internal/apperrors"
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
	clouddrive.CloudDriveFileSrvClient

	renames    []recordedRename
	moves      []recordedMove
	deletes    []string
	propCounts map[string][2]int64 // path -> [files, folders]
	propErr    error
	deleteErr  error

	listBlock bool
}

func (s *stubCloudDriveRenameRPC) RenameFile(ctx context.Context, in *clouddrive.RenameFileRequest, _ ...grpc.CallOption) (*clouddrive.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.renames = append(s.renames, recordedRename{
		oldPath: in.GetTheFilePath(),
		newName: in.GetNewName(),
	})
	newFull := path.Join(path.Dir(in.GetTheFilePath()), in.GetNewName())
	return &clouddrive.FileOperationResult{
		Success:         true,
		ResultFilePaths: []string{newFull},
	}, nil
}

func (s *stubCloudDriveRenameRPC) MoveFile(ctx context.Context, in *clouddrive.MoveFileRequest, _ ...grpc.CallOption) (*clouddrive.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.moves = append(s.moves, recordedMove{
		paths: append([]string(nil), in.GetTheFilePaths()...),
		dest:  in.GetDestPath(),
	})
	return &clouddrive.FileOperationResult{Success: true}, nil
}

func (s *stubCloudDriveRenameRPC) GetFileDetailProperties(ctx context.Context, in *clouddrive.FileRequest, _ ...grpc.CallOption) (*clouddrive.FileDetailProperties, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.propErr != nil {
		return nil, s.propErr
	}
	c := s.propCounts[in.GetPath()]
	return &clouddrive.FileDetailProperties{
		TotalFileCount:   c[0],
		TotalFolderCount: c[1],
	}, nil
}

func (s *stubCloudDriveRenameRPC) DeleteFile(ctx context.Context, in *clouddrive.FileRequest, _ ...grpc.CallOption) (*clouddrive.FileOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.deleteErr != nil {
		return nil, s.deleteErr
	}
	s.deletes = append(s.deletes, in.GetPath())
	return &clouddrive.FileOperationResult{Success: true}, nil
}

func (s *stubCloudDriveRenameRPC) ListAllOfflineFiles(ctx context.Context, _ *clouddrive.OfflineFileListAllRequest, _ ...grpc.CallOption) (*clouddrive.OfflineFileListAllResult, error) {
	if s.listBlock {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	return &clouddrive.OfflineFileListAllResult{PageNo: 1, PageCount: 1}, nil
}

func newStubCloudDrive(rpc *stubCloudDriveRenameRPC) *CloudDriveDownloader {
	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.savePath = "/115open/Bangumi"
	dl.cloudName = "115open"
	dl.cloudAcctID = "uid-1"
	dl.limiter = nil
	return dl
}

func TestCloudDriveDownloader_RPCTimeoutBecomesNetworkError(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{listBlock: true}
	dl := newStubCloudDrive(rpc)
	dl.rpcTimeout = 30 * time.Millisecond

	// 调用方 ctx 未取消，单次 RPC 超时应返回 NetworkError 以便上层重试
	_, err := dl.ListTorrents(context.Background())
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !apperrors.IsNetworkError(err) {
		t.Fatalf("expected NetworkError on per-RPC timeout, got: %v", err)
	}

	// 若是调用方主动取消 ctx，则不视为 NetworkError
	callerCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = dl.ListTorrents(callerCtx)
	if err == nil {
		t.Fatal("expected canceled error")
	}
	if apperrors.IsNetworkError(err) {
		t.Fatalf("caller cancellation should not be NetworkError: %v", err)
	}
}

func TestCloudDriveDownloader_RenameFlattens115WrapperAndCleansEmptyDir(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propCounts: map[string][2]int64{
			"/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv": {0, 0},
		},
	}
	dl := newStubCloudDrive(rpc)
	hash := "aaaa1111bbbb2222cccc3333dddd4444eeee5555"
	dl.taskFolders[hash] = "/115open/Bangumi/败犬女主太多了/Season 1"

	oldPath := "/115open/Bangumi/败犬女主太多了/Season 1/[ANi] 败犬女主太多了 - 01.mkv/[ANi] 败犬女主太多了 - 01.mkv"
	if err := dl.Rename(context.Background(), hash, oldPath, "败犬女主太多了 S01E01.mkv"); err != nil {
		t.Fatalf("Rename error: %v", err)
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

func TestCloudDriveDownloader_RenameKeepsNonEmptyBatchFolder(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propCounts: map[string][2]int64{
			"/115open/Bangumi/合集番/Season 1/[Sub] 合集 [01-12]": {11, 0},
		},
	}
	dl := newStubCloudDrive(rpc)
	hash := "batchhash"
	dl.taskFolders[hash] = "/115open/Bangumi/合集番/Season 1"

	oldPath := "/115open/Bangumi/合集番/Season 1/[Sub] 合集 [01-12]/ep01.mkv"
	if err := dl.Rename(context.Background(), hash, oldPath, "合集番 S01E01.mkv"); err != nil {
		t.Fatalf("Rename error: %v", err)
	}

	if len(rpc.moves) != 1 {
		t.Fatalf("expected 1 move, got %+v", rpc.moves)
	}
	if len(rpc.deletes) != 0 {
		t.Fatalf("non-empty batch dir should not be deleted, got deletes=%v", rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameSkipsAlreadyRenamedInTargetDir(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{}
	dl := newStubCloudDrive(rpc)
	hash := "samehash"
	dl.taskFolders[hash] = "/115open/Bangumi/败犬女主太多了/Season 1"

	oldPath := "/115open/Bangumi/败犬女主太多了/Season 1/败犬女主太多了 S01E01.mkv"
	if err := dl.Rename(context.Background(), hash, oldPath, "败犬女主太多了 S01E01.mkv"); err != nil {
		t.Fatalf("Rename error: %v", err)
	}
	if len(rpc.renames) != 0 || len(rpc.moves) != 0 || len(rpc.deletes) != 0 {
		t.Fatalf("expected no RPC calls for already-renamed file, got renames=%+v moves=%+v deletes=%+v",
			rpc.renames, rpc.moves, rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameUnknownHashDoesInPlaceOnly(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{}
	dl := newStubCloudDrive(rpc)

	// hash 未在 taskFolders 记录时，不应把文件误移到根目录 /115open/Bangumi
	oldPath := "/115open/Bangumi/Anime/Season 1/raw.mkv"
	if err := dl.Rename(context.Background(), "unrecorded-hash", oldPath, "Anime S01E01.mkv"); err != nil {
		t.Fatalf("Rename error: %v", err)
	}
	if len(rpc.renames) != 1 || rpc.renames[0].newName != "Anime S01E01.mkv" {
		t.Fatalf("renames = %+v", rpc.renames)
	}
	if len(rpc.moves) != 0 || len(rpc.deletes) != 0 {
		t.Fatalf("unrecorded hash should not move or delete parent dirs, got moves=%+v deletes=%+v", rpc.moves, rpc.deletes)
	}
}

func TestCloudDriveDownloader_RenameIgnoresCleanupPermissionError(t *testing.T) {
	rpc := &stubCloudDriveRenameRPC{
		propErr: status.Error(codes.PermissionDenied, "view properties permission required"),
	}
	dl := newStubCloudDrive(rpc)
	hash := "noperm"
	dl.taskFolders[hash] = "/115open/Bangumi/Anime/Season 1"

	oldPath := "/115open/Bangumi/Anime/Season 1/wrapper/raw.mkv"
	if err := dl.Rename(context.Background(), hash, oldPath, "Anime S01E01.mkv"); err != nil {
		t.Fatalf("cleanup permission error should not fail Rename, got: %v", err)
	}
	if len(rpc.renames) != 1 || len(rpc.moves) != 1 {
		t.Fatalf("expected rename and move to complete, got renames=%+v moves=%+v", rpc.renames, rpc.moves)
	}
}
