package download

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/download/clouddrivepb"
	"goto-bangumi/internal/network"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestQBDownloader(t *testing.T, token string, fn roundTripFunc) *QBittorrentDownloader {
	t.Helper()
	dl := NewQBittorrentDownloader()
	if err := dl.Init(&conf.DownloaderConfig{
		Type:  "qbittorrent",
		Host:  "http://qb.local:8080",
		Token: token,
	}); err != nil {
		t.Fatalf("Init error: %v", err)
	}
	client, err := network.New(
		network.WithTransport(fn),
		network.WithRetry(0, 0, 0),
		network.WithNoCache(),
		network.WithHeader("Authorization", "Bearer "+token),
	)
	if err != nil {
		t.Fatalf("network.New error: %v", err)
	}
	dl.client.Close()
	dl.client = client
	t.Cleanup(client.Close)
	return dl
}

func TestQBittorrentDownloader_ListTorrents(t *testing.T) {
	var gotPath, gotCategory, gotAuth string
	dl := newTestQBDownloader(t, "secret-api-key", func(r *http.Request) (*http.Response, error) {
		gotPath = r.URL.Path
		gotCategory = r.URL.Query().Get("category")
		gotAuth = r.Header.Get("Authorization")

		resp := []qbTorrentInfo{
			{
				Hash:         "AABBCCDD11223344556677889900AABBCCDD1122",
				InfoHashV1:   "111122223333444455556666777788889999AAAA",
				Name:         "[ANi] 下载中番剧 - 01.mp4",
				SavePath:     "/downloads/Bangumi/AnimeA/Season 1",
				State:        "downloading",
				Progress:     0.5,
				Eta:          120,
				CompletionOn: -1,
				Category:     "GotoBangumi",
			},
			{
				Hash:         "11223344556677889900aabbccdd112233445566",
				Name:         "[ANi] 已完成番剧 - 02.mp4",
				SavePath:     "/downloads/Bangumi/AnimeB/Season 1",
				State:        "uploading",
				Progress:     1.0,
				Eta:          8640000,
				CompletionOn: 1700000000,
				Category:     "GotoBangumi",
			},
			{
				Hash:         "deadbeef00000000000000000000000000000001",
				Name:         "[ANi] 错误番剧 - 03.mp4",
				SavePath:     "/downloads/Bangumi/AnimeC/Season 1",
				State:        "error",
				CompletionOn: -1,
				Category:     "GotoBangumi",
			},
			{
				Hash:         "deadbeef00000000000000000000000000000002",
				Name:         "[ANi] 缺文件番剧 - 04.mp4",
				SavePath:     "/downloads/Bangumi/AnimeD/Season 1",
				State:        "missingFiles",
				CompletionOn: 1700000001,
				Category:     "GotoBangumi",
			},
		}
		data, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("json.Marshal error: %v", err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(data)),
		}, nil
	})

	items, err := dl.ListTorrents(context.Background())
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}

	if gotPath != qbAPIInfo {
		t.Errorf("request path = %q, want %q", gotPath, qbAPIInfo)
	}
	if gotCategory != qbCategory {
		t.Errorf("category = %q, want %q", gotCategory, qbCategory)
	}
	if gotAuth != "Bearer secret-api-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer secret-api-key")
	}
	if len(items) != 4 {
		t.Fatalf("len(items) = %d, want 4", len(items))
	}

	// 1. 下载中（同时校验 Hash / InfoHashV1 统一小写）
	if items[0].Hash != "aabbccdd11223344556677889900aabbccdd1122" {
		t.Errorf("items[0].Hash = %q", items[0].Hash)
	}
	if items[0].InfoHashV1 != "111122223333444455556666777788889999aaaa" {
		t.Errorf("items[0].InfoHashV1 = %q", items[0].InfoHashV1)
	}
	if items[0].Status != DownloadStatusDownloading || items[0].ETA != 120 {
		t.Errorf("items[0] = %+v, want downloading/eta=120", items[0])
	}

	// 2. 已完成
	if items[1].Status != DownloadStatusCompleted {
		t.Errorf("items[1] = %+v, want completed", items[1])
	}

	// 3. error 状态
	if items[2].Status != DownloadStatusError {
		t.Errorf("items[2].Status = %d, want DownloadStatusError", items[2].Status)
	}

	// 4. missingFiles 即使曾完成也优先标为错误
	if items[3].Status != DownloadStatusError {
		t.Errorf("items[3].Status = %d, want DownloadStatusError", items[3].Status)
	}
}

func TestQBittorrentDownloader_ListTorrentsUnauthorized(t *testing.T) {
	dl := newTestQBDownloader(t, "bad-token", func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Status:     http.StatusText(http.StatusUnauthorized),
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
		}, nil
	})

	_, err := dl.ListTorrents(context.Background())
	if err == nil {
		t.Fatal("expected error for HTTP 401")
	}
	if !errors.Is(err, apperrors.ErrConfig) || apperrors.IsRetryable(err) {
		t.Errorf("401 should be ErrConfig and not retryable: %v", err)
	}
}

func TestQBittorrentDownloader_CheckErrorKind(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantKind  error
		retryable bool
	}{
		{"404地址配错透传ErrNotFound且不可重试", http.StatusNotFound, apperrors.ErrNotFound, false},
		{"403token无效透传ErrConfig且不可重试", http.StatusForbidden, apperrors.ErrConfig, false},
		{"502暂时不可用透传ErrTransient且可重试", http.StatusBadGateway, apperrors.ErrTransient, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dl := newTestQBDownloader(t, "token", func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tt.status,
					Status:     http.StatusText(tt.status),
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(nil)),
				}, nil
			})

			err := dl.Check(context.Background())
			if err == nil {
				t.Fatal("expected error")
			}
			if !errors.Is(err, tt.wantKind) {
				t.Errorf("errors.Is(err, %v) = false (err=%v)", tt.wantKind, err)
			}
			if got := apperrors.IsRetryable(err); got != tt.retryable {
				t.Errorf("IsRetryable = %v, want %v (err=%v)", got, tt.retryable, err)
			}
		})
	}
}

func TestQBittorrentDownloader_CheckEmptyToken(t *testing.T) {
	dl := newTestQBDownloader(t, "", func(r *http.Request) (*http.Response, error) {
		t.Fatal("should not send request when token is empty")
		return nil, nil
	})

	err := dl.Check(context.Background())
	if err == nil {
		t.Fatal("expected error when token is empty")
	}
	if apperrors.IsRetryable(err) {
		t.Fatalf("empty token should not be retryable: %v", err)
	}
}

func TestQBittorrentDownloader_AddResolvesRelativeSavePath(t *testing.T) {
	var gotSavePath string
	dl := newTestQBDownloader(t, "secret-api-key", func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm error: %v", err)
		}
		gotSavePath = r.FormValue("savepath")
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader([]byte("Ok."))),
		}, nil
	})
	dl.config.SavePath = "/downloads/Bangumi"

	hash, err := dl.Add(context.Background(), &TorrentInfo{
		Hash:      "AABB11223344556677889900AABB112233445566",
		MagnetURI: "magnet:?xt=urn:btih:aabb11223344556677889900aabb112233445566",
	}, "败犬女主太多了 (2024)/Season 1")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	if hash != "aabb11223344556677889900aabb112233445566" {
		t.Errorf("hash = %q", hash)
	}
	want := "/downloads/Bangumi/败犬女主太多了 (2024)/Season 1"
	if gotSavePath != want {
		t.Errorf("savepath = %q, want %q", gotSavePath, want)
	}
}

func TestQBittorrentDownloader_ListFilesAndRenameFiles(t *testing.T) {
	type renameCall struct {
		hash, oldPath, newPath string
	}
	var renameCalls []renameCall

	dl := newTestQBDownloader(t, "secret-api-key", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case qbAPIGetFiles:
			resp := []qbTorrentFile{
				{Name: "合集目录/ep01.mkv"},
				{Name: "败犬女主太多了 S01E02.mkv"},
			}
			data, _ := json.Marshal(resp)
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(data)),
			}, nil
		case qbAPIRenameFile:
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm error: %v", err)
			}
			renameCalls = append(renameCalls, renameCall{
				hash:    r.FormValue("hash"),
				oldPath: r.FormValue("oldPath"),
				newPath: r.FormValue("newPath"),
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		}
	})

	ref := TorrentRef{Hash: "hash-qb-1", SavePath: "败犬女主太多了/Season 1"}
	files, err := dl.ListFiles(context.Background(), ref)
	if err != nil {
		t.Fatalf("ListFiles error: %v", err)
	}
	if len(files) != 2 || files[0].Key != "合集目录/ep01.mkv" || files[0].Name != "ep01.mkv" {
		t.Fatalf("ListFiles = %+v", files)
	}

	if err := dl.RenameFiles(context.Background(), ref, []RenamePlan{
		{Key: files[0].Key, NewName: "败犬女主太多了 S01E01.mkv"},
		{Key: files[1].Key, NewName: "败犬女主太多了 S01E02.mkv"}, // 已同名且在根目录，应跳过
	}); err != nil {
		t.Fatalf("RenameFiles error: %v", err)
	}
	if len(renameCalls) != 1 || renameCalls[0].oldPath != "合集目录/ep01.mkv" || renameCalls[0].newPath != "败犬女主太多了 S01E01.mkv" {
		t.Fatalf("renameCalls = %+v", renameCalls)
	}
}

type fakeSubFilesStream struct {
	grpc.ClientStream
	replies []*clouddrivepb.SubFilesReply
	idx     int
}

func (s *fakeSubFilesStream) Recv() (*clouddrivepb.SubFilesReply, error) {
	if s.idx >= len(s.replies) {
		return nil, io.EOF
	}
	r := s.replies[s.idx]
	s.idx++
	return r, nil
}

type fakeCloudDriveRPC struct {
	clouddrivepb.CloudDriveFileSrvClient
	listPages  map[uint32]*clouddrivepb.OfflineFileListAllResult
	listCalls  atomic.Int32
	subReplies map[string][]*clouddrivepb.SubFilesReply
}

func (f *fakeCloudDriveRPC) ListAllOfflineFiles(_ context.Context, in *clouddrivepb.OfflineFileListAllRequest, _ ...grpc.CallOption) (*clouddrivepb.OfflineFileListAllResult, error) {
	f.listCalls.Add(1)
	if res, ok := f.listPages[in.GetPage()]; ok {
		return res, nil
	}
	return &clouddrivepb.OfflineFileListAllResult{PageNo: in.GetPage(), PageCount: in.GetPage()}, nil
}

func (f *fakeCloudDriveRPC) GetSubFiles(_ context.Context, in *clouddrivepb.ListSubFileRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[clouddrivepb.SubFilesReply], error) {
	return &fakeSubFilesStream{replies: f.subReplies[in.GetPath()]}, nil
}

func TestCloudDriveDownloader_ListTorrentsAndMetaCache(t *testing.T) {
	rpc := &fakeCloudDriveRPC{
		listPages: map[uint32]*clouddrivepb.OfflineFileListAllResult{
			1: {
				PageNo:    1,
				PageCount: 5, // 验证最多只拉 cloudDriveMaxOfflinePages (2) 页
				OfflineFiles: []*clouddrivepb.OfflineFile{
					{
						InfoHash:    "AAAA1111BBBB2222CCCC3333DDDD4444EEEE5555",
						Name:        "[ANi] 中间态100% - 01.mkv",
						Status:      clouddrivepb.OfflineFileStatus_OFFLINE_DOWNLOADING,
						PercendDone: 100.0, // 115open 实测会出现 100% 但仍为 DOWNLOADING
					},
					{
						InfoHash:    "1111222233334444555566667777888899990000",
						Name:        "[ANi] 已完成 - 02.mkv",
						FileId:      "fid-done-1",
						Status:      clouddrivepb.OfflineFileStatus_OFFLINE_FINISHED,
						PercendDone: 100.0,
					},
				},
			},
			2: {
				PageNo:    2,
				PageCount: 5,
				OfflineFiles: []*clouddrivepb.OfflineFile{
					{
						InfoHash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
						Name:     "[ANi] 离线失败 - 03.mkv",
						Status:   clouddrivepb.OfflineFileStatus_OFFLINE_ERROR,
					},
				},
			},
			3: {
				PageNo:    3,
				PageCount: 5,
				OfflineFiles: []*clouddrivepb.OfflineFile{
					{
						InfoHash: "shouldnotbereached0000000000000000000000",
						Name:     "page 3 task",
						Status:   clouddrivepb.OfflineFileStatus_OFFLINE_FINISHED,
					},
				},
			},
		},
		subReplies: map[string][]*clouddrivepb.SubFilesReply{
			"/115open/Bangumi/TestAnime/Season 1": {
				{
					SubFiles: []*clouddrivepb.CloudDriveFile{
						{
							Id:           "fid-done-1",
							Name:         "[ANi] 已完成 - 02.mkv",
							FullPathName: "/115open/Bangumi/TestAnime/Season 1/[ANi] 已完成 - 02.mkv",
							IsDirectory:  true,
						},
					},
				},
			},
			"/115open/Bangumi/TestAnime/Season 1/[ANi] 已完成 - 02.mkv": {
				{
					SubFiles: []*clouddrivepb.CloudDriveFile{
						{
							Id:           "fid-file-1",
							Name:         "[ANi] 已完成 - 02.mkv",
							FullPathName: "/115open/Bangumi/TestAnime/Season 1/[ANi] 已完成 - 02.mkv/[ANi] 已完成 - 02.mkv",
							IsDirectory:  false,
						},
					},
				},
			},
		},
	}

	dl := NewCloudDriveDownloader()
	dl.rpc = rpc
	dl.savePath = "/115open/Bangumi"
	dl.cloudName = "115open"
	dl.cloudAcctID = "uid-1"

	ctx := context.Background()
	items, err := dl.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}

	if got := rpc.listCalls.Load(); got != cloudDriveMaxOfflinePages {
		t.Errorf("ListAllOfflineFiles calls = %d, want %d", got, cloudDriveMaxOfflinePages)
	}
	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(items))
	}

	// 1. 100% 但仍为 OFFLINE_DOWNLOADING -> 不能算完成
	if items[0].Hash != "aaaa1111bbbb2222cccc3333dddd4444eeee5555" {
		t.Errorf("items[0].Hash = %q", items[0].Hash)
	}
	if items[0].Status != DownloadStatusDownloading || items[0].ETA != -1 {
		t.Errorf("items[0] = %+v, want downloading/eta=-1", items[0])
	}
	if items[0].SavePath != "/115open/Bangumi" {
		t.Errorf("items[0].SavePath = %q, want configured savePath", items[0].SavePath)
	}

	// 2. OFFLINE_FINISHED -> 完成
	if items[1].Status != DownloadStatusCompleted || items[1].ETA != 0 {
		t.Errorf("items[1] = %+v, want completed", items[1])
	}
	if items[1].SavePath != "/115open/Bangumi" {
		t.Errorf("items[1].SavePath = %q", items[1].SavePath)
	}

	// 3. OFFLINE_ERROR -> DownloadStatusError
	if items[2].Status != DownloadStatusError {
		t.Errorf("items[2].Status = %d, want DownloadStatusError", items[2].Status)
	}

	// 4. 随后调 ListFiles 直接用 TorrentRef.SavePath 定位季目录（无内存目录缓存依赖），并复用 ListTorrents 缓存的 FileId
	beforeCalls := rpc.listCalls.Load()
	files, err := dl.ListFiles(ctx, TorrentRef{
		Hash:     "1111222233334444555566667777888899990000",
		SavePath: "TestAnime/Season 1",
	})
	if err != nil {
		t.Fatalf("ListFiles error: %v", err)
	}
	if afterCalls := rpc.listCalls.Load(); afterCalls != beforeCalls {
		t.Errorf("ListFiles unexpectedly called ListAllOfflineFiles (%d -> %d)", beforeCalls, afterCalls)
	}
	wantKey := "/115open/Bangumi/TestAnime/Season 1/[ANi] 已完成 - 02.mkv/[ANi] 已完成 - 02.mkv"
	wantName := "[ANi] 已完成 - 02.mkv"
	if len(files) != 1 || files[0].Key != wantKey || files[0].Name != wantName {
		t.Errorf("ListFiles = %+v, want [{Key:%q Name:%q}]", files, wantKey, wantName)
	}
}
