package handlers

import (
	"context"
	"errors"
	"testing"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
)

type stubListDownloader struct {
	download.BaseDownloader
	items []*model.TorrentDownloadInfo
	err   error
}

func (d *stubListDownloader) ListTorrents(context.Context) ([]*model.TorrentDownloadInfo, error) {
	if d.err != nil {
		return nil, d.err
	}
	return d.items, nil
}

func newTestDB(t *testing.T, torrents ...*model.Torrent) *database.DB {
	t.Helper()
	dsn := ":memory:"
	db, err := database.NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, tr := range torrents {
		if err := db.CreateTorrent(context.Background(), tr); err != nil {
			t.Fatalf("CreateTorrent error: %v", err)
		}
	}
	return db
}

func loadTorrent(t *testing.T, db *database.DB, link string) model.Torrent {
	t.Helper()
	var got model.Torrent
	if err := db.Where("link = ?", link).First(&got).Error; err != nil {
		t.Fatalf("query torrent %s error: %v", link, err)
	}
	return got
}

func TestDownloadingHandler_RetriesNetworkErrorWithoutReturningErr(t *testing.T) {
	dl := download.NewDownloadClient()
	dl.Downloader = &stubListDownloader{
		err: &apperrors.NetworkError{Err: errors.New("temporary failure")},
	}
	handler := NewDownloadingHandler(nil, dl)
	task := model.NewAddTask(
		&model.Torrent{Link: "torrent-net", Name: "torrent"},
		model.NewBangumi(),
	)
	task.Guids = []string{"aabbcc"}

	res := handler(context.Background(), []*model.Task{task})

	if len(res.Results) != 0 {
		t.Fatalf("expected empty per-task results on network retry, got %+v", res.Results)
	}
	if res.PollAfter != networkRetryInterval {
		t.Fatalf("PollAfter = %v, want %v", res.PollAfter, networkRetryInterval)
	}
}

func TestDownloadingHandler_NonNetworkErrorTerminatesAllTasks(t *testing.T) {
	dl := download.NewDownloadClient()
	dl.Downloader = &stubListDownloader{
		err: errors.New("API key invalid"),
	}
	handler := NewDownloadingHandler(nil, dl)
	t1 := model.NewAddTask(&model.Torrent{Link: "t1", Name: "t1"}, model.NewBangumi())
	t2 := model.NewAddTask(&model.Torrent{Link: "t2", Name: "t2"}, model.NewBangumi())

	res := handler(context.Background(), []*model.Task{t1, t2})

	for _, tk := range []*model.Task{t1, t2} {
		if res.Results[tk].Err == nil {
			t.Errorf("task %s expected non-nil Err on auth failure", tk.Torrent.Link)
		}
	}
}

func TestDownloadingHandler_MatchesByV1V2AndInstantComplete(t *testing.T) {
	trHybrid := &model.Torrent{Link: "https://example.com/hybrid.torrent", Name: "Hybrid Anime - 01"}
	trInstant := &model.Torrent{Link: "https://example.com/instant.torrent", Name: "115 Instant - 02"}
	db := newTestDB(t, trHybrid, trInstant)

	stub := &stubListDownloader{
		items: []*model.TorrentDownloadInfo{
			{
				// 模拟 qBittorrent libtorrent 2.x hybrid 种子：主 hash 为截断 v2，同时带 v1/v2
				Hash:       "v2canonical11112222333344445555666677778",
				InfoHashV1: "v1hash0000111122223333444455556666777788",
				InfoHashV2: "v2canonical111122223333444455556666777789999aaaabbbbccccddddeeee",
				Status:     model.DownloadStatusDownloading,
				ETA:        120,
			},
			{
				// 模拟 115 秒传：首次查表即已完成
				Hash:   "115instant000011112222333344445555666677",
				Status: model.DownloadStatusCompleted,
				ETA:    0,
			},
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub
	handler := NewDownloadingHandler(db, dl)

	taskHybrid := model.NewAddTask(trHybrid, model.NewBangumi())
	taskHybrid.Guids = []string{"V1HASH0000111122223333444455556666777788"} // 大小写不敏感匹配 InfoHashV1

	taskInstant := model.NewAddTask(trInstant, model.NewBangumi())
	taskInstant.Guids = []string{"115instant000011112222333344445555666677"}

	res := handler(context.Background(), []*model.Task{taskHybrid, taskInstant})

	// 1. hybrid 任务确认拿到 qB 真实主 hash 并落库 DownloadSending，继续等待（ETA=120 -> 30s）
	if taskHybrid.Torrent.DownloadUID != "v2canonical11112222333344445555666677778" {
		t.Fatalf("hybrid DownloadUID = %q, want canonical hash", taskHybrid.Torrent.DownloadUID)
	}
	if r := res.Results[taskHybrid]; r.Err != nil || r.PollAfter != 30*time.Second {
		t.Fatalf("hybrid result = %+v, want PollAfter=30s", r)
	}
	dbHybrid := loadTorrent(t, db, trHybrid.Link)
	if dbHybrid.DownloadUID != taskHybrid.Torrent.DownloadUID || dbHybrid.Downloaded != model.DownloadSending {
		t.Fatalf("db hybrid = %+v, want DUID + DownloadSending", dbHybrid)
	}

	// 2. 115 秒传任务单轮同时完成入列确认 + 下载完成，直接推进 PhaseRenaming
	if taskInstant.Torrent.DownloadUID != "115instant000011112222333344445555666677" {
		t.Fatalf("instant DownloadUID = %q", taskInstant.Torrent.DownloadUID)
	}
	if r := res.Results[taskInstant]; r.Err != nil || r.PollAfter != 0 {
		t.Fatalf("instant result = %+v, want zero PhaseResult (advance)", r)
	}
	dbInstant := loadTorrent(t, db, trInstant.Link)
	if dbInstant.DownloadUID != taskInstant.Torrent.DownloadUID || dbInstant.Downloaded != model.DownloadDone {
		t.Fatalf("db instant = %+v, want DUID + DownloadDone", dbInstant)
	}

	// 整批 PollAfter 取剩下等待任务的最小间隔
	if res.PollAfter != 30*time.Second {
		t.Fatalf("batch PollAfter = %v, want 30s", res.PollAfter)
	}
}

func TestDownloadingHandler_CheckMissThresholdAndMinPoll(t *testing.T) {
	trMissing := &model.Torrent{Link: "https://example.com/missing.torrent", Name: "Silent Fail"}
	trSlow := &model.Torrent{Link: "https://example.com/slow.torrent", Name: "Slow Anime", DownloadUID: "slowhash"}
	db := newTestDB(t, trMissing, trSlow)

	stub := &stubListDownloader{
		items: []*model.TorrentDownloadInfo{
			{
				Hash:   "slowhash",
				Status: model.DownloadStatusDownloading,
				ETA:    3600, // 300s
			},
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub
	handler := NewDownloadingHandler(db, dl)

	taskMissing := model.NewAddTask(trMissing, model.NewBangumi())
	taskMissing.Guids = []string{"ghosthash"}
	taskSlow := model.NewAddTask(trSlow, model.NewBangumi())

	// 前 maxCheckMisses-1 次允许重试，且整批 PollAfter 取较小的 5s（而非 300s）
	for i := 1; i < maxCheckMisses; i++ {
		res := handler(context.Background(), []*model.Task{taskMissing, taskSlow})
		if res.Results[taskMissing].Err != nil {
			t.Fatalf("attempt %d should retry, got err=%v", i, res.Results[taskMissing].Err)
		}
		if res.PollAfter != checkMissInterval {
			t.Fatalf("attempt %d batch PollAfter = %v, want %v", i, res.PollAfter, checkMissInterval)
		}
	}

	// 第 maxCheckMisses 次仍未命中 -> 确认静默添加失败，终止任务并标 DB 错误
	res := handler(context.Background(), []*model.Task{taskMissing, taskSlow})
	if res.Results[taskMissing].Err == nil {
		t.Fatal("expected error after maxCheckMisses")
	}
	if got := loadTorrent(t, db, trMissing.Link); got.Downloaded != model.DownloadError {
		t.Errorf("db Downloaded = %d, want DownloadError", got.Downloaded)
	}
	if res.PollAfter != 300*time.Second {
		t.Errorf("batch PollAfter after missing task failed = %v, want 300s", res.PollAfter)
	}
}

func TestDownloadingHandler_ErrorTimeoutAndDisappeared(t *testing.T) {
	trErr := &model.Torrent{Link: "https://example.com/err.torrent", Name: "Error Task", DownloadUID: "errhash"}
	trTimeout := &model.Torrent{Link: "https://example.com/timeout.torrent", Name: "Timeout Task", DownloadUID: "timeouthash"}
	trGone := &model.Torrent{Link: "https://example.com/gone.torrent", Name: "Gone Task", DownloadUID: "gonehash"}
	trCD2 := &model.Torrent{Link: "https://example.com/cd2.torrent", Name: "CD2 Task", DownloadUID: "cd2hash"}
	db := newTestDB(t, trErr, trTimeout, trGone, trCD2)

	stub := &stubListDownloader{
		items: []*model.TorrentDownloadInfo{
			{Hash: "errhash", Status: model.DownloadStatusError},
			{Hash: "timeouthash", Status: model.DownloadStatusDownloading, ETA: 60},
			{Hash: "cd2hash", Status: model.DownloadStatusDownloading, ETA: -1},
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub
	handler := NewDownloadingHandler(db, dl)

	taskErr := model.NewAddTask(trErr, model.NewBangumi())
	taskTimeout := model.NewAddTask(trTimeout, model.NewBangumi())
	taskTimeout.StartTime = time.Now().Add(-5 * time.Hour)
	taskGone := model.NewAddTask(trGone, model.NewBangumi())
	taskCD2 := model.NewAddTask(trCD2, model.NewBangumi())

	// 第 1 轮：err 与 timeout 立即终止；gone 计 1 次缺失；cd2 无 ETA 默认 15s
	res := handler(context.Background(), []*model.Task{taskErr, taskTimeout, taskGone, taskCD2})
	if res.Results[taskErr].Err == nil {
		t.Error("expected err for DownloadStatusError")
	}
	if res.Results[taskTimeout].Err == nil {
		t.Error("expected err for 4h timeout")
	}
	if res.Results[taskGone].Err != nil || res.Results[taskGone].PollAfter != missingRetryInterval {
		t.Errorf("gone attempt 1 = %+v, want PollAfter=%v", res.Results[taskGone], missingRetryInterval)
	}
	if res.Results[taskCD2].Err != nil || res.Results[taskCD2].PollAfter != defaultPollInterval {
		t.Errorf("cd2 = %+v, want PollAfter=%v", res.Results[taskCD2], defaultPollInterval)
	}
	if loadTorrent(t, db, trErr.Link).Downloaded != model.DownloadError {
		t.Error("err torrent should be marked DownloadError in DB")
	}
	if loadTorrent(t, db, trTimeout.Link).Downloaded != model.DownloadError {
		t.Error("timeout torrent should be marked DownloadError in DB")
	}

	// gone 第 2 次缺失仍重试，第 3 次缺失标记失败
	res = handler(context.Background(), []*model.Task{taskGone})
	if res.Results[taskGone].Err != nil {
		t.Fatalf("gone attempt 2 should retry, got %v", res.Results[taskGone].Err)
	}
	res = handler(context.Background(), []*model.Task{taskGone})
	if res.Results[taskGone].Err == nil {
		t.Fatal("gone attempt 3 should fail")
	}
	if loadTorrent(t, db, trGone.Link).Downloaded != model.DownloadError {
		t.Error("gone torrent should be marked DownloadError in DB")
	}
}
