package download

import (
	"context"
	"strings"
	"testing"

	"goto-bangumi/internal/model"
)

func newTestMock(t *testing.T) *MockDownloader {
	t.Helper()
	d := NewMockDownloader()
	err := d.Init(&model.DownloaderConfig{
		Type:     "mock",
		SavePath: "/downloads/Bangumi",
		Host:     "127.0.0.1:8080",
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	return d
}

func findInList(items []*model.TorrentDownloadInfo, hash string) *model.TorrentDownloadInfo {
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
		if info.Status != model.DownloadStatusCompleted {
			t.Errorf("preloaded torrent %s Status = %d, want DownloadStatusCompleted", hash, info.Status)
		}
		if info.ETA != 0 {
			t.Errorf("preloaded torrent %s ETA = %d, want 0", hash, info.ETA)
		}
	}

	files, err := d.GetTorrentFiles(ctx, "1317e47882474c771e29ed2271b282fbfb56e7d2")
	if err != nil {
		t.Fatalf("GetTorrentFiles error: %v", err)
	}
	if len(files) != 1 {
		t.Errorf("files count = %d, want 1", len(files))
	}
}

func TestMockDownloader_AddAndProgress(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	torrentInfo := &model.TorrentInfo{
		Name:       "Test Anime - 01",
		InfoHashV1: "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
		InfoHashV2: "ffff6666777788889999000011112222333344445555666677778888",
	}
	hashes, err := d.Add(ctx, torrentInfo, "/downloads/test")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	if len(hashes) != 2 {
		t.Fatalf("hashes count = %d, want 2", len(hashes))
	}

	// 第 1 次批量拉取：去重后仅返回 1 条（使用主 hash），未完成，ETA=200
	items, err := d.ListTorrents(ctx)
	if err != nil {
		t.Fatalf("ListTorrents error: %v", err)
	}
	if len(items) != len(MockTorrentInfos)+1 {
		t.Fatalf("ListTorrents count = %d, want %d", len(items), len(MockTorrentInfos)+1)
	}
	info := findInList(items, hashes[0])
	if info == nil {
		t.Fatalf("added torrent %s missing from ListTorrents", hashes[0])
	}
	if info.Status != model.DownloadStatusDownloading {
		t.Errorf("query 1: Status=%d, want downloading", info.Status)
	}
	if info.ETA != 200 {
		t.Errorf("query 1: ETA = %d, want 200", info.ETA)
	}

	// 第 2 次批量拉取：未完成，ETA=100
	items, _ = d.ListTorrents(ctx)
	info = findInList(items, hashes[0])
	if info.Status != model.DownloadStatusDownloading {
		t.Errorf("query 2: Status=%d, want downloading", info.Status)
	}
	if info.ETA != 100 {
		t.Errorf("query 2: ETA = %d, want 100", info.ETA)
	}

	// 第 3 次批量拉取：已完成，ETA=0
	items, _ = d.ListTorrents(ctx)
	info = findInList(items, hashes[0])
	if info.Status != model.DownloadStatusCompleted {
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

	torrentInfo := &model.TorrentInfo{
		Name:       "Rename Test",
		InfoHashV1: "rename111122223333444455556666777788889999",
	}
	hashes, _ := d.Add(ctx, torrentInfo, "/downloads/original")
	hash := hashes[0]

	files, _ := d.GetTorrentFiles(ctx, hash)
	if len(files) != 1 || files[0] != "[Mock] Rename Test.mp4" {
		t.Fatalf("initial files = %v, want [\"[Mock] Rename Test.mp4\"]", files)
	}

	if err := d.Rename(ctx, hash, "[Mock] Rename Test.mp4", "Rename Test - S01E01.mp4"); err != nil {
		t.Fatalf("Rename failed: err=%v", err)
	}

	files, _ = d.GetTorrentFiles(ctx, hash)
	if files[0] != "Rename Test - S01E01.mp4" {
		t.Errorf("after rename: files[0] = %q, want %q", files[0], "Rename Test - S01E01.mp4")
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

func TestMockDownloader_DeleteAliased(t *testing.T) {
	d := newTestMock(t)
	ctx := context.Background()

	torrentInfo := &model.TorrentInfo{
		Name:       "Aliased Delete Test",
		InfoHashV1: "v1hash11112222333344445555666677778888aaaa",
		InfoHashV2: "v2hash99998888777766665555444433332222111100001111",
	}
	hashes, _ := d.Add(ctx, torrentInfo, "/downloads/test")
	if len(hashes) != 2 {
		t.Fatalf("expected 2 hashes, got %d", len(hashes))
	}

	// Delete by v1 hash only
	d.Delete(ctx, []string{hashes[0]})

	// v2 hash 对应的对象也已清理
	files, _ := d.GetTorrentFiles(ctx, hashes[1])
	if len(files) != 0 {
		t.Fatalf("v2 hash should be deleted when v1 is deleted, got files=%v", files)
	}
	items, _ := d.ListTorrents(ctx)
	if findInList(items, hashes[0]) != nil || findInList(items, hashes[1]) != nil {
		t.Fatal("deleted aliased torrent still present in ListTorrents")
	}
}

// 编译期接口一致性检查
var _ BaseDownloader = (*MockDownloader)(nil)

func TestMockDownloader_InterfaceLifecycle(t *testing.T) {
	// 通过 BaseDownloader 接口使用，模拟真实消费者的完整使用流程
	var d BaseDownloader = NewMockDownloader()
	ctx := context.Background()

	// 1. Init
	err := d.Init(&model.DownloaderConfig{
		Type:     "mock",
		SavePath: "/downloads/Bangumi",
		Host:     "127.0.0.1:8080",
	})
	if err != nil {
		t.Fatalf("Init error: %v", err)
	}

	// 2. Add 种子
	torrentInfo := &model.TorrentInfo{
		Name:       "Lifecycle Test Anime - 01",
		InfoHashV1: "lifecycle1111222233334444555566667777aaaa",
	}
	hashes, err := d.Add(ctx, torrentInfo, "/downloads/lifecycle")
	if err != nil {
		t.Fatalf("Add error: %v", err)
	}
	if len(hashes) == 0 {
		t.Fatal("Add should return at least one hash")
	}
	hash := hashes[0]

	// 3. 批量轮询 ListTorrents 直到完成
	var info *model.TorrentDownloadInfo
	for i := 0; i < 5; i++ {
		items, err := d.ListTorrents(ctx)
		if err != nil {
			t.Fatalf("ListTorrents error: %v", err)
		}
		info = findInList(items, hash)
		if info == nil {
			t.Fatalf("added torrent %s missing from ListTorrents", hash)
		}
		if info.Status == model.DownloadStatusCompleted {
			break
		}
	}
	if info == nil || info.Status != model.DownloadStatusCompleted {
		t.Errorf("torrent should be completed after polling, got %+v", info)
	}

	// 4. GetTorrentFiles
	files, err := d.GetTorrentFiles(ctx, hash)
	if err != nil {
		t.Fatalf("GetTorrentFiles error: %v", err)
	}
	if len(files) == 0 {
		t.Error("expected at least one file")
	}

	// 5. Rename
	oldName := files[0]
	newName := "Lifecycle Test - S01E01.mp4"
	if err := d.Rename(ctx, hash, oldName, newName); err != nil {
		t.Fatalf("Rename failed: err=%v", err)
	}
	files, _ = d.GetTorrentFiles(ctx, hash)
	if files[0] != newName {
		t.Errorf("after rename: files[0] = %q, want %q", files[0], newName)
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
	if err := dl.Init(&model.DownloaderConfig{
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

	// GetTorrentFiles 返回空切片
	files, err := d.GetTorrentFiles(ctx, fakeHash)
	if err != nil {
		t.Errorf("GetTorrentFiles error: %v", err)
	}
	if len(files) != 0 {
		t.Errorf("GetTorrentFiles should return empty slice, got %v", files)
	}

	// Rename 对不存在的 hash 不报错
	if err := d.Rename(ctx, fakeHash, "old", "new"); err != nil {
		t.Errorf("Rename error: %v", err)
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
