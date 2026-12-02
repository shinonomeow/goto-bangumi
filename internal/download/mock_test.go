package download

import (
	"context"
	"strings"
	"testing"

	"goto-bangumi/internal/conf"
)

func newTestMock(t *testing.T) *MockDownloader {
	t.Helper()
	d := NewMockDownloader()
	err := d.Init(&conf.DownloaderConfig{
		Type:     "mock",
		SavePath: "/downloads/Bangumi",
		Host:     "127.0.0.1:8080",
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	return d
}

func findInList(items []*TorrentDownloadInfo, hash string) *TorrentDownloadInfo {
	for _, item := range items {
		if strings.EqualFold(item.Hash, hash) {
			return item
		}
	}
	return nil
}

func TestNewMockDownloader(t *testing.T) {
	d := newTestMock(t)

	if d.torrents == nil {
		t.Fatal("torrents map should be initialized")
	}
	if d.completionThreshold != 3 {
		t.Errorf("completionThreshold = %d, want 3", d.completionThreshold)
	}
}

func TestMockDownloader_PreloadedData(t *testing.T) {
	d := newTestMock(t)

	if len(d.torrents) != len(MockTorrentInfos) {
		t.Errorf("torrents count = %d, want %d", len(d.torrents), len(MockTorrentInfos))
	}

	ctx := context.Background()
	items, err := d.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}
	if len(items) != len(MockTorrentInfos) {
		t.Fatalf("ListTorrents count = %d, want %d", len(items), len(MockTorrentInfos))
	}

	for hash := range MockTorrentInfos {
		info := findInList(items, hash)
		if info == nil {
			t.Fatalf("preloaded torrent %s missing from ListTorrents", hash)
		}
		if info.Status != DownloadStatusCompleted {
			t.Errorf("preloaded torrent %s Status = %d, want DownloadStatusCompleted", hash, info.Status)
		}
		if info.ETA != 0 {
			t.Errorf("preloaded torrent %s ETA = %d, want 0", hash, info.ETA)
		}
	}

	files, err := d.ListFiles(ctx, TorrentRef{Hash: "1317e47882474c771e29ed2271b282fbfb56e7d2"})
	if err != nil {
		t.Fatalf("ListFiles error: %v", err)
	}
	if len(files) != 1 {
		t.Errorf("files count = %d, want 1", len(files))
	}
}

func TestMockDownloader_AddAndProgress(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	torrentInfo := &TorrentInfo{
		Name: "Test Anime - 01",
		Hash: "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
	}
	hash, err := d.Add(ctx, torrentInfo, "/downloads/test")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	if hash != torrentInfo.Hash {
		t.Fatalf("hash = %q, want %q", hash, torrentInfo.Hash)
	}

	// 第 1 次批量拉取：返回 1 条（使用主 hash），未完成，ETA=200
	items, err := d.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}
	if len(items) != len(MockTorrentInfos)+1 {
		t.Fatalf("ListTorrents count = %d, want %d", len(items), len(MockTorrentInfos)+1)
	}
	info := findInList(items, hash)
	if info == nil {
		t.Fatalf("added torrent %s missing from ListTorrents", hash)
	}
	if info.Status != DownloadStatusDownloading {
		t.Errorf("query 1: Status=%d, want downloading", info.Status)
	}
	if info.ETA != 200 {
		t.Errorf("query 1: ETA = %d, want 200", info.ETA)
	}

	// 第 2 次批量拉取：未完成，ETA=100
	items, _ = d.ListTorrents(ctx)
	info = findInList(items, hash)
	if info.Status != DownloadStatusDownloading {
		t.Errorf("query 2: Status=%d, want downloading", info.Status)
	}
	if info.ETA != 100 {
		t.Errorf("query 2: ETA = %d, want 100", info.ETA)
	}

	// 第 3 次批量拉取：已完成，ETA=0
	items, _ = d.ListTorrents(ctx)
	info = findInList(items, hash)
	if info.Status != DownloadStatusCompleted {
		t.Errorf("query 3: Status=%d, want completed", info.Status)
	}
	if info.ETA != 0 {
		t.Errorf("query 3: ETA = %d, want 0", info.ETA)
	}
}

func TestMockDownloader_DeleteAndList(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	hash := "1317e47882474c771e29ed2271b282fbfb56e7d2"

	items, err := d.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}
	if findInList(items, hash) == nil {
		t.Fatalf("preloaded torrent %s should exist in ListTorrents", hash)
	}

	if err := d.Delete(ctx, []string{hash}); err != nil {
		t.Fatalf("Delete failed: err=%v", err)
	}

	items, err = d.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents after delete error: %v", err)
	}
	if findInList(items, hash) != nil {
		t.Fatal("deleted torrent should not exist in ListTorrents")
	}
}

func TestMockDownloader_RenameAndMove(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	torrentInfo := &TorrentInfo{
		Name: "Rename Test",
		Hash: "rename1111222233334444555566667777888899",
	}
	hash, _ := d.Add(ctx, torrentInfo, "/downloads/original")

	files, _ := d.ListFiles(ctx, TorrentRef{Hash: hash})
	if len(files) != 1 || files[0].Key != "[Mock] Rename Test.mp4" || files[0].Name != "[Mock] Rename Test.mp4" {
		t.Fatalf("initial files = %+v, want [Mock] Rename Test.mp4", files)
	}

	if err := d.RenameFiles(ctx, TorrentRef{Hash: hash}, []RenamePlan{
		{Key: files[0].Key, NewName: "Rename Test - S01E01.mp4"},
	}); err != nil {
		t.Fatalf("RenameFiles failed: err=%v", err)
	}

	files, _ = d.ListFiles(ctx, TorrentRef{Hash: hash})
	if files[0].Key != "Rename Test - S01E01.mp4" {
		t.Errorf("after rename: files[0] = %+v, want %q", files[0], "Rename Test - S01E01.mp4")
	}

	if err := d.Move(ctx, []string{hash}, "/downloads/moved"); err != nil {
		t.Fatalf("Move failed: err=%v", err)
	}

	items, _ := d.ListTorrents(ctx)
	info := findInList(items, hash)
	if info == nil || info.SavePath != "/downloads/moved" {
		t.Errorf("after move: info = %+v, want SavePath=/downloads/moved", info)
	}
}

func TestMockDownloader_HashNormalizedLowercase(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	upperHash := "AAAA1111BBBB2222CCCC3333DDDD4444EEEE5555"
	torrentInfo := &TorrentInfo{
		Name: "Uppercase Hash Test",
		Hash: upperHash,
	}
	hash, err := d.Add(ctx, torrentInfo, "/downloads/test")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	want := strings.ToLower(upperHash)
	if hash != want {
		t.Fatalf("hash = %q, want %q", hash, want)
	}

	d.Delete(ctx, []string{hash})
	items, _ := d.ListTorrents(ctx)
	if findInList(items, hash) != nil {
		t.Fatal("deleted torrent still present in ListTorrents")
	}
}

// 编译期接口一致性检查
var _ BaseDownloader = (*MockDownloader)(nil)

func TestMockDownloader_InterfaceLifecycle(t *testing.T) {
	// 通过 BaseDownloader 接口使用，模拟真实消费者的完整使用流程
	var d BaseDownloader = NewMockDownloader()
	ctx := context.Background()

	// 1. Init
	err := d.Init(&conf.DownloaderConfig{
		Type:     "mock",
		SavePath: "/downloads/Bangumi",
		Host:     "127.0.0.1:8080",
	})
	if err != nil {
		t.Fatalf("Init error: %v", err)
	}

	// 2. Add 种子
	torrentInfo := &TorrentInfo{
		Name: "Lifecycle Test Anime - 01",
		Hash: "lifecycle1111222233334444555566667777aaa",
	}
	hash, err := d.Add(ctx, torrentInfo, "/downloads/lifecycle")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	if hash == "" {
		t.Fatal("Add should return non-empty hash")
	}

	// 3. 批量轮询 ListTorrents 直到完成
	var info *TorrentDownloadInfo
	for i := 0; i < 5; i++ {
		items, err := d.ListTorrents(ctx)
		if err != nil {
			t.Fatalf("ListTorrents error: %v", err)
		}
		info = findInList(items, hash)
		if info == nil {
			t.Fatalf("added torrent %s missing from ListTorrents", hash)
		}
		if info.Status == DownloadStatusCompleted {
			break
		}
	}
	if info == nil || info.Status != DownloadStatusCompleted {
		t.Errorf("torrent should be completed after polling, got %+v", info)
	}

	// 4. ListFiles
	ref := TorrentRef{Hash: hash}
	files, err := d.ListFiles(ctx, ref)
	if err != nil {
		t.Fatalf("ListFiles error: %v", err)
	}
	if len(files) == 0 {
		t.Error("expected at least one file")
	}

	// 5. RenameFiles
	newName := "Lifecycle Test - S01E01.mp4"
	if err := d.RenameFiles(ctx, ref, []RenamePlan{{Key: files[0].Key, NewName: newName}}); err != nil {
		t.Fatalf("RenameFiles failed: err=%v", err)
	}
	files, _ = d.ListFiles(ctx, ref)
	if files[0].Key != newName {
		t.Errorf("after rename: files[0] = %+v, want %q", files[0], newName)
	}

	// 6. Move
	if err := d.Move(ctx, []string{hash}, "/downloads/final"); err != nil {
		t.Fatalf("Move failed: err=%v", err)
	}
	items, _ := d.ListTorrents(ctx)
	info = findInList(items, hash)
	if info == nil || info.SavePath != "/downloads/final" {
		t.Errorf("after move: info = %+v, want SavePath=/downloads/final", info)
	}

	// 7. Delete
	if err := d.Delete(ctx, []string{hash}); err != nil {
		t.Fatalf("Delete failed: err=%v", err)
	}
	items, _ = d.ListTorrents(ctx)
	if findInList(items, hash) != nil {
		t.Error("deleted torrent should not appear in ListTorrents")
	}
}

func TestDownloadClient_ListTorrents(t *testing.T) {
	dl := NewDownloadClient()
	if err := dl.Init(&conf.DownloaderConfig{
		Type:     "mock",
		SavePath: "/downloads/Bangumi",
	}); err != nil {
		t.Fatalf("Init error: %v", err)
	}

	ctx := context.Background()
	hash := "1317e47882474c771e29ed2271b282fbfb56e7d2"

	items, err := dl.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}
	info := findInList(items, hash)
	if info == nil {
		t.Fatalf("torrent %s not found in ListTorrents", hash)
	}
	if info.SavePath != "我推的孩子/Season 2" {
		t.Errorf("SavePath = %q, want %q", info.SavePath, "我推的孩子/Season 2")
	}
}

func TestMockDownloader_NonExistentHash(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()
	fakeHash := "0000000000000000000000000000000000000000"
	ref := TorrentRef{Hash: fakeHash}

	// ListFiles 返回空切片
	files, err := d.ListFiles(ctx, ref)
	if err != nil {
		t.Errorf("ListFiles error: %v", err)
	}
	if len(files) != 0 {
		t.Errorf("ListFiles should return empty slice, got %v", files)
	}

	// RenameFiles 对不存在的 hash 不报错
	if err := d.RenameFiles(ctx, ref, []RenamePlan{{Key: "old", NewName: "new"}}); err != nil {
		t.Errorf("RenameFiles error: %v", err)
	}

	// Delete 对不存在的 hash 不报错
	if err := d.Delete(ctx, []string{fakeHash}); err != nil {
		t.Errorf("Delete error: %v", err)
	}
}

func TestNewDownloader_MockType(t *testing.T) {
	d := NewDownloader("mock")
	if d == nil {
		t.Fatal("NewDownloader('mock') returned nil")
	}
	if _, ok := d.(*MockDownloader); !ok {
		t.Errorf("NewDownloader('mock') returned %T, want *MockDownloader", d)
	}
}
