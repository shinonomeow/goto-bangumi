package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
)

type stubDownloader struct {
	download.BaseDownloader

	mu        sync.Mutex
	addFn     func(ctx context.Context, info *download.TorrentInfo, savePath string) (string, error)
	listFn    func(ctx context.Context) ([]*download.TorrentDownloadInfo, error)
	deleteFn  func(ctx context.Context, hashes []string) error
	addCalls  int
	listCalls int
	deleted   []string
}

func (s *stubDownloader) Add(ctx context.Context, info *download.TorrentInfo, savePath string) (string, error) {
	s.mu.Lock()
	s.addCalls++
	fn := s.addFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, info, savePath)
	}
	return info.Hash, nil
}

func (s *stubDownloader) ListTorrents(ctx context.Context) ([]*download.TorrentDownloadInfo, error) {
	s.mu.Lock()
	s.listCalls++
	fn := s.listFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil, nil
}

func (s *stubDownloader) Delete(ctx context.Context, hashes []string) error {
	s.mu.Lock()
	s.deleted = append(s.deleted, hashes...)
	fn := s.deleteFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, hashes)
	}
	return nil
}

func (s *stubDownloader) getAddCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addCalls
}

func (s *stubDownloader) getListCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listCalls
}

func newTestDB(t *testing.T) *database.DB {
	t.Helper()
	dsn := ":memory:"
	db, err := database.NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedBangumi(t *testing.T, db *database.DB, title string) *model.Anime {
	t.Helper()
	a := &model.Anime{
		Title:  title,
		Year:   "2025",
		Season: 1,
	}
	if err := db.Anime.Create(context.Background(), a); err != nil {
		t.Fatalf("Anime.Create error: %v", err)
	}
	return a
}

func fastOptions(renameEnabled bool) Options {
	return Options{
		MaxDownload:      4,
		MaxRename:        4,
		RenameEnabled:    renameEnabled,
		SlotTimeout:      200 * time.Millisecond,
		DownloadTimeout:  time.Hour,
		BatchDebounce:    10 * time.Millisecond,
		MissingInterval:  10 * time.Millisecond,
		MaxMissingChecks: 3,
		DefaultPoll:      15 * time.Millisecond,
		ListRetryInitial: 10 * time.Millisecond,
		ListRetryMax:     30 * time.Millisecond,
		AddRetry:         RetryPolicy{Max: 2, Delay: 10 * time.Millisecond},
		RenameRetry:      RetryPolicy{Max: 2, Delay: 10 * time.Millisecond},
	}
}

func startPipeline(t *testing.T, p *Pipeline) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	p.Start(ctx)
	t.Cleanup(func() {
		cancel()
		p.Wait()
	})
	return cancel
}

func loadTorrent(t *testing.T, db *database.DB, link string) model.Torrent {
	t.Helper()
	got, err := db.Torrent.GetByURL(context.Background(), link)
	if err != nil {
		t.Fatalf("GetByURL(%s) error: %v", link, err)
	}
	return *got
}

func waitUntil(t *testing.T, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func magnetLink(suffix string) (string, string) {
	// 构造 40 位十六进制 v1 hash
	hex := fmt.Sprintf("%040x", suffix)
	if len(hex) > 40 {
		hex = hex[:40]
	}
	return "magnet:?xt=urn:btih:" + hex, hex
}

func TestPipeline_EndToEndDebouncedBatchAndRename(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "败犬女主太多了")

	link1, hash1 := magnetLink("ep01")
	link2, hash2 := magnetLink("ep02")
	link3, hash3 := magnetLink("ep03")

	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return []*download.TorrentDownloadInfo{
				{Hash: hash1, Status: download.DownloadStatusCompleted},
				{Hash: hash2, Status: download.DownloadStatusCompleted},
				{Hash: hash3, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	opts := fastOptions(true)
	opts.BatchDebounce = 40 * time.Millisecond
	p := New(db, dl, nil, opts)
	var renamed atomic.Int32
	p.renameFn = func(_ context.Context, _ *model.Torrent, _ *model.Anime) error {
		renamed.Add(1)
		return nil
	}
	startPipeline(t, p)

	for i, link := range []string{link1, link2, link3} {
		created, err := p.Enqueue(context.Background(), &model.Torrent{
			Link:      link,
			Name:      fmt.Sprintf("[ANi] 败犬女主太多了 - %02d", i+1),
			AnimeID: model.UintPtr(b.ID),
			Anime:   b,
		})
		if err != nil || !created {
			t.Fatalf("Enqueue %d = (%v, %v), want (true, nil)", i, created, err)
		}
	}
	// 同 link 重复入队应幂等返回 false
	if created, err := p.Enqueue(context.Background(), &model.Torrent{Link: link1, AnimeID: model.UintPtr(b.ID)}); err != nil || created {
		t.Fatalf("duplicate Enqueue = (%v, %v), want (false, nil)", created, err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return renamed.Load() == 3 &&
			loadTorrent(t, db, link1).Status == model.TorrentCompleted &&
			loadTorrent(t, db, link2).Status == model.TorrentCompleted &&
			loadTorrent(t, db, link3).Status == model.TorrentCompleted
	})

	if got := stub.getListCalls(); got != 1 {
		t.Fatalf("listCalls = %d, want 1 (debounced into single batch)", got)
	}
}

func TestPipeline_RenameDisabledCompletesAndNotifies(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "弹珠汽水瓶里的千岁同学")
	link, hash := magnetLink("norename")

	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return []*download.TorrentDownloadInfo{
				{Hash: hash, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(false))
	var renameCalled atomic.Bool
	var notified atomic.Bool
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error {
		renameCalled.Store(true)
		return nil
	}
	p.notifyFn = func(_ context.Context, tr *model.Torrent, bg *model.Anime) {
		if tr.Link == link && bg != nil && bg.EffectiveTitle() == "弹珠汽水瓶里的千岁同学" {
			notified.Store(true)
		}
	}
	startPipeline(t, p)

	if _, err := p.Enqueue(context.Background(), &model.Torrent{
		Link:      link,
		Name:      "[ANi] 弹珠汽水瓶里的千岁同学 - 01",
		AnimeID: model.UintPtr(b.ID),
		Anime:   b,
	}); err != nil {
		t.Fatalf("Enqueue error: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return notified.Load() && loadTorrent(t, db, link).Status == model.TorrentCompleted
	})
	if renameCalled.Load() {
		t.Fatal("renameFn should not be called when RenameEnabled is false")
	}
}

func TestPipeline_SlotLimitAndTimeoutYield(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "慢速番剧")

	link1, hash1 := magnetLink("slot1")
	link2, hash2 := magnetLink("slot2")

	var finishAll atomic.Bool
	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			st := download.DownloadStatusDownloading
			if finishAll.Load() {
				st = download.DownloadStatusCompleted
			}
			return []*download.TorrentDownloadInfo{
				{Hash: hash1, Status: st, ETA: -1},
				{Hash: hash2, Status: st, ETA: -1},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	opts := fastOptions(true)
	opts.MaxDownload = 1
	opts.SlotTimeout = 60 * time.Millisecond
	p := New(db, dl, nil, opts)
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error { return nil }
	startPipeline(t, p)

	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: link1, Name: "ep01", AnimeID: model.UintPtr(b.ID), Anime: b})
	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: link2, Name: "ep02", AnimeID: model.UintPtr(b.ID), Anime: b})

	// 初始只能推 1 个进入下载，第 2 个保持 pending
	waitUntil(t, time.Second, func() bool {
		return loadTorrent(t, db, link1).Status == model.TorrentDownloading
	})
	if got := loadTorrent(t, db, link2).Status; got != model.TorrentPending {
		t.Fatalf("link2 status while slot full = %s, want pending", got)
	}

	// 超过 SlotTimeout (60ms) 后自动让位，第 2 个应无需等待第 1 个完成即可推入下载
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, link2).Status == model.TorrentDownloading
	})

	finishAll.Store(true)
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, link1).Status == model.TorrentCompleted &&
			loadTorrent(t, db, link2).Status == model.TorrentCompleted
	})
}

func TestPipeline_RecoverResumesAllIncompleteStagesAndRespectsSlots(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "重启恢复番剧")

	linkPending, hashPending := magnetLink("rec-pending")
	linkDownloading, hashDownloading := magnetLink("rec-downloading")
	linkDownloaded, hashDownloaded := magnetLink("rec-downloaded")

	now := time.Now()
	_ = db.Torrent.Create(context.Background(), &model.Torrent{
		Link:      linkPending,
		Name:      "pending ep",
		AnimeID: model.UintPtr(b.ID),
		Status:    model.TorrentPending,
	})
	_ = db.Torrent.Create(context.Background(), &model.Torrent{
		Link:        linkDownloading,
		Name:        "downloading ep",
		DownloadUID: hashDownloading,
		PushedAt:    &now,
		AnimeID:   model.UintPtr(b.ID),
		Status:      model.TorrentDownloading,
	})
	_ = db.Torrent.Create(context.Background(), &model.Torrent{
		Link:        linkDownloaded,
		Name:        "downloaded ep",
		DownloadUID: hashDownloaded,
		PushedAt:    &now,
		AnimeID:   model.UintPtr(b.ID),
		Status:      model.TorrentDownloaded,
	})

	var allowDownloadFinish atomic.Bool
	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			st := download.DownloadStatusDownloading
			if allowDownloadFinish.Load() {
				st = download.DownloadStatusCompleted
			}
			return []*download.TorrentDownloadInfo{
				{Hash: hashDownloading, Status: st, ETA: -1},
				{Hash: hashPending, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	opts := fastOptions(true)
	opts.MaxDownload = 1
	opts.SlotTimeout = time.Hour // 不自动让位，严格检验恢复的 downloading 占住槽位
	p := New(db, dl, nil, opts)
	var renamedLinks sync.Map
	p.renameFn = func(_ context.Context, tr *model.Torrent, _ *model.Anime) error {
		renamedLinks.Store(tr.Link, true)
		return nil
	}
	startPipeline(t, p)

	// 1. recovered downloaded 应直接进入重命名并完成，不占下载槽位
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, linkDownloaded).Status == model.TorrentCompleted
	})

	// 2. recovered downloading 占住了唯一的下载槽位，pending 不应被提前推送
	time.Sleep(50 * time.Millisecond)
	if got := stub.getAddCalls(); got != 0 {
		t.Fatalf("addCalls while recovered downloading holds slot = %d, want 0", got)
	}
	if got := loadTorrent(t, db, linkPending).Status; got != model.TorrentPending {
		t.Fatalf("pending status = %s, want pending", got)
	}

	// 3. 放行下载完成后，recovered downloading 推进完成，槽位释放，pending 顺利推完并全部完成
	allowDownloadFinish.Store(true)
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, linkDownloading).Status == model.TorrentCompleted &&
			loadTorrent(t, db, linkPending).Status == model.TorrentCompleted
	})
	if got := stub.getAddCalls(); got != 1 {
		t.Fatalf("total addCalls = %d, want 1 (only pending should call Add)", got)
	}
}

func TestPipeline_AddAndRenameRetriesAndPreciseRetryFromFailedStage(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "精准重试测试")
	link, hash := magnetLink("retry-precise")

	var addFailCount atomic.Int32
	addFailCount.Store(2) // 前 2 次暂时性失败，第 3 次成功（AddRetry.Max=2 允许重试 2 次）
	stub := &stubDownloader{
		addFn: func(_ context.Context, info *download.TorrentInfo, _ string) (string, error) {
			if addFailCount.Add(-1) >= 0 {
				return "", apperrors.Mark(errors.New("temporary add timeout"), apperrors.ErrTransient)
			}
			return info.Hash, nil
		},
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return []*download.TorrentDownloadInfo{
				{Hash: hash, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(true))
	var failRename atomic.Bool
	failRename.Store(true)
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error {
		if failRename.Load() {
			return errors.New("episode parse failed") // 非暂时性错误，直接失败不重试
		}
		return nil
	}
	startPipeline(t, p)

	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: link, Name: "ep01", AnimeID: model.UintPtr(b.ID), Anime: b})

	// 应成功度过 Add 重试与下载，在 Rename 阶段落入 failed 并记录阶段与错误信息
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, link).Status == model.TorrentFailed
	})
	failed := loadTorrent(t, db, link)
	if failed.FailedStage != model.StageRenaming {
		t.Fatalf("FailedStage = %q, want %q", failed.FailedStage, model.StageRenaming)
	}
	if failed.ErrorMsg == "" {
		t.Fatal("ErrorMsg should be recorded in DB")
	}
	addsBeforeRetry := stub.getAddCalls()
	if addsBeforeRetry != 3 {
		t.Fatalf("addCalls = %d, want 3 (1 initial + 2 retries)", addsBeforeRetry)
	}

	// 修复重命名后调用 Retry：应直接从 downloaded 重命名完成，绝不再调 dl.Add
	failRename.Store(false)
	if err := p.Retry(context.Background(), link); err != nil {
		t.Fatalf("Retry error: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, link).Status == model.TorrentCompleted
	})
	if got := stub.getAddCalls(); got != addsBeforeRetry {
		t.Fatalf("addCalls after renaming retry = %d, want %d (should not re-download)", got, addsBeforeRetry)
	}
	completed := loadTorrent(t, db, link)
	if completed.FailedStage != "" || completed.ErrorMsg != "" {
		t.Fatalf("failed fields should be cleared after recovery: stage=%q msg=%q", completed.FailedStage, completed.ErrorMsg)
	}
}

func TestPipeline_WatcherListTransientBackoffDoesNotKillTorrents(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "断网退避测试")
	link, hash := magnetLink("backoff")

	var listAttempts atomic.Int32
	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			if listAttempts.Add(1) <= 3 {
				return nil, apperrors.Mark(errors.New("connection refused"), apperrors.ErrTransient)
			}
			return []*download.TorrentDownloadInfo{
				{Hash: hash, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(true))
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error { return nil }
	startPipeline(t, p)

	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: link, Name: "ep01", AnimeID: model.UintPtr(b.ID), Anime: b})

	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, link).Status == model.TorrentCompleted
	})
	if got := listAttempts.Load(); got < 4 {
		t.Fatalf("listAttempts = %d, want >= 4", got)
	}
}

func TestPipeline_WatcherHybridHashMissingTimeoutAndError(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "监控边界测试")

	linkHybrid, v1Hash := magnetLink("hybrid")
	linkMissing, missingHash := magnetLink("missing")
	linkErr, errHash := magnetLink("dlerr")
	linkTimeout, timeoutHash := magnetLink("timeout")

	now := time.Now()
	expired := now.Add(-5 * time.Hour)
	for _, tr := range []*model.Torrent{
		{Link: linkHybrid, Name: "hybrid", DownloadUID: v1Hash, PushedAt: &now, AnimeID: model.UintPtr(b.ID), Status: model.TorrentDownloading},
		{Link: linkMissing, Name: "missing", DownloadUID: missingHash, PushedAt: &now, AnimeID: model.UintPtr(b.ID), Status: model.TorrentDownloading},
		{Link: linkErr, Name: "dlerr", DownloadUID: errHash, PushedAt: &now, AnimeID: model.UintPtr(b.ID), Status: model.TorrentDownloading},
		{Link: linkTimeout, Name: "timeout", DownloadUID: timeoutHash, PushedAt: &expired, AnimeID: model.UintPtr(b.ID), Status: model.TorrentDownloading},
	} {
		if err := db.Torrent.Create(context.Background(), tr); err != nil {
			t.Fatalf("seed torrent error: %v", err)
		}
	}

	const canonicalV2 = "v2canonical11112222333344445555666677778"
	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return []*download.TorrentDownloadInfo{
				{Hash: canonicalV2, InfoHashV1: v1Hash, Status: download.DownloadStatusCompleted},
				{Hash: errHash, Status: download.DownloadStatusError},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(true))
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error { return nil }
	startPipeline(t, p)

	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, linkHybrid).Status == model.TorrentCompleted &&
			loadTorrent(t, db, linkErr).Status == model.TorrentFailed &&
			loadTorrent(t, db, linkTimeout).Status == model.TorrentFailed &&
			loadTorrent(t, db, linkMissing).Status == model.TorrentFailed
	})

	if got := loadTorrent(t, db, linkHybrid).DownloadUID; got != canonicalV2 {
		t.Fatalf("hybrid DownloadUID = %q, want %q", got, canonicalV2)
	}
	for _, link := range []string{linkErr, linkTimeout, linkMissing} {
		tr := loadTorrent(t, db, link)
		if tr.FailedStage != model.StageDownloading || tr.ErrorMsg == "" {
			t.Fatalf("torrent %s failed metadata = (stage=%q, msg=%q), want downloading + non-empty msg",
				link, tr.FailedStage, tr.ErrorMsg)
		}
	}
}

func TestPipeline_WatcherConfigErrorStopsWithoutCorruptingDownloading(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "鉴权错误测试")
	link, hash := magnetLink("autherr")
	now := time.Now()
	_ = db.Torrent.Create(context.Background(), &model.Torrent{
		Link:        link,
		Name:        "auth ep",
		DownloadUID: hash,
		PushedAt:    &now,
		AnimeID:   model.UintPtr(b.ID),
		Status:      model.TorrentDownloading,
	})

	stub := &stubDownloader{
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return nil, apperrors.Mark(errors.New("invalid api token"), apperrors.ErrConfig)
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(true))
	startPipeline(t, p)

	waitUntil(t, time.Second, func() bool {
		return stub.getListCalls() == 1
	})
	time.Sleep(60 * time.Millisecond)
	if got := stub.getListCalls(); got != 1 {
		t.Fatalf("listCalls on non-retryable config error = %d, want 1", got)
	}
	if got := loadTorrent(t, db, link).Status; got != model.TorrentDownloading {
		t.Fatalf("torrent status = %s, want downloading (preserved for reload recovery)", got)
	}
}

func TestPipeline_DisableAndDeleteCancelInFlightAndFreeSlot(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "取消测试")

	linkBlocked, _ := magnetLink("blocked")
	linkNext, hashNext := magnetLink("next")

	addStarted := make(chan struct{})
	stub := &stubDownloader{
		addFn: func(ctx context.Context, info *download.TorrentInfo, _ string) (string, error) {
			if info.Hash != hashNext {
				select {
				case <-addStarted:
				default:
					close(addStarted)
				}
				<-ctx.Done()
				return "", ctx.Err()
			}
			return info.Hash, nil
		},
		listFn: func(context.Context) ([]*download.TorrentDownloadInfo, error) {
			return []*download.TorrentDownloadInfo{
				{Hash: hashNext, Status: download.DownloadStatusCompleted},
			}, nil
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	opts := fastOptions(true)
	opts.MaxDownload = 1
	p := New(db, dl, nil, opts)
	p.renameFn = func(context.Context, *model.Torrent, *model.Anime) error { return nil }
	startPipeline(t, p)

	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: linkBlocked, Name: "blocked", AnimeID: model.UintPtr(b.ID), Anime: b})
	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: linkNext, Name: "next", AnimeID: model.UintPtr(b.ID), Anime: b})

	select {
	case <-addStarted:
	case <-time.After(time.Second):
		t.Fatal("blocked task did not start Add")
	}

	// 禁用阻塞中的任务：应立即取消其 ctx、不标失败、写 disabled 并释放槽位让 linkNext 完成
	if err := p.Disable(context.Background(), &model.Torrent{Link: linkBlocked, Name: "blocked", AnimeID: model.UintPtr(b.ID)}); err != nil {
		t.Fatalf("Disable error: %v", err)
	}
	if got := loadTorrent(t, db, linkBlocked).Status; got != model.TorrentDisabled {
		t.Fatalf("disabled torrent status = %s, want disabled", got)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return loadTorrent(t, db, linkNext).Status == model.TorrentCompleted
	})

	// Delete 应同时调用下载器 Delete 并删除 DB 记录
	if err := p.Delete(context.Background(), linkNext, true); err != nil {
		t.Fatalf("Delete error: %v", err)
	}
	if _, err := db.Torrent.GetByURL(context.Background(), linkNext); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after Delete, got %v", err)
	}
	stub.mu.Lock()
	deleted := append([]string(nil), stub.deleted...)
	stub.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != hashNext {
		t.Fatalf("downloader.Delete hashes = %v, want [%s]", deleted, hashNext)
	}
}

func TestPipeline_GracefulShutdownPreservesInFlightStatus(t *testing.T) {
	db := newTestDB(t)
	b := seedBangumi(t, db, "优雅关闭测试")
	link, _ := magnetLink("shutdown")

	addEntered := make(chan struct{})
	stub := &stubDownloader{
		addFn: func(ctx context.Context, _ *download.TorrentInfo, _ string) (string, error) {
			close(addEntered)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	dl := download.NewDownloadClient()
	dl.Downloader = stub

	p := New(db, dl, nil, fastOptions(true))
	ctx, cancel := context.WithCancel(context.Background())
	p.Start(ctx)

	_, _ = p.Enqueue(context.Background(), &model.Torrent{Link: link, Name: "ep01", AnimeID: model.UintPtr(b.ID), Anime: b})
	select {
	case <-addEntered:
	case <-time.After(time.Second):
		t.Fatal("Add did not start")
	}

	cancel()
	p.Wait()

	// 取消导致的退出绝不能将种子标为 failed，仍应保持 pending 供重启恢复
	if got := loadTorrent(t, db, link).Status; got != model.TorrentPending {
		t.Fatalf("status after graceful shutdown = %s, want pending", got)
	}
}
