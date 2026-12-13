// Package pipeline 实现以数据库状态为单一事实来源的种子生命周期流水线：
// pending（待推送）-> downloading（批量下载监控）-> downloaded（待重命名）-> completed（已完成），
// 失败统一落库 failed（附带 failed_stage 与 error_msg）支持精准断点重试，
// 启动或热重载时自动从数据库恢复所有未完成种子。
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rename"
)

// Options 配置流水线并发上限、超时与重试策略。
// 零值字段会自动填充默认生产参数。
type Options struct {
	MaxDownload      int           // 最大同时占用下载槽位的任务数（默认 4）
	MaxRename        int           // 最大并发重命名数（默认 4）
	RenameEnabled    bool          // 是否启用重命名；关闭时下载完成后直接标记 completed 并发送通知
	SlotTimeout      time.Duration // 下载槽位超时让位时间（默认 10m，<=0 表示不自动让位）
	DownloadTimeout  time.Duration // 单个种子总下载超时时间（默认 4h）
	BatchDebounce    time.Duration // 新任务进入下载监控后的防抖凑批窗口（默认 2s）
	MissingInterval  time.Duration // 种子暂未出现在下载器列表中的重试间隔（默认 5s）
	MaxMissingChecks int           // 种子连续缺失判定失败的阈值（默认 6）
	DefaultPoll      time.Duration // 无有效 ETA 时的默认批量轮询间隔（默认 15s）
	ListRetryInitial time.Duration // ListTorrents 暂时性错误初始退避间隔（默认 15s）
	ListRetryMax     time.Duration // ListTorrents 暂时性错误最大退避间隔（默认 60s）
	AddRetry         RetryPolicy   // 推送下载重试策略（默认 5 次 × 10s）
	RenameRetry      RetryPolicy   // 重命名重试策略（默认 3 次 × 15s）
}

// DefaultOptions 返回生产环境默认配置。
func DefaultOptions(renameEnabled bool) Options {
	return Options{
		MaxDownload:      4,
		MaxRename:        4,
		RenameEnabled:    renameEnabled,
		SlotTimeout:      10 * time.Minute,
		DownloadTimeout:  4 * time.Hour,
		BatchDebounce:    2 * time.Second,
		MissingInterval:  5 * time.Second,
		MaxMissingChecks: 6,
		DefaultPoll:      15 * time.Second,
		ListRetryInitial: 15 * time.Second,
		ListRetryMax:     60 * time.Second,
		AddRetry:         RetryPolicy{Max: 5, Delay: 10 * time.Second},
		RenameRetry:      RetryPolicy{Max: 3, Delay: 15 * time.Second},
	}
}

func normalizeOptions(opts Options) Options {
	def := DefaultOptions(opts.RenameEnabled)
	if opts.MaxDownload <= 0 {
		opts.MaxDownload = def.MaxDownload
	}
	if opts.MaxRename <= 0 {
		opts.MaxRename = def.MaxRename
	}
	if opts.SlotTimeout == 0 {
		opts.SlotTimeout = def.SlotTimeout
	}
	if opts.DownloadTimeout == 0 {
		opts.DownloadTimeout = def.DownloadTimeout
	}
	if opts.BatchDebounce <= 0 {
		opts.BatchDebounce = def.BatchDebounce
	}
	if opts.MissingInterval <= 0 {
		opts.MissingInterval = def.MissingInterval
	}
	if opts.MaxMissingChecks <= 0 {
		opts.MaxMissingChecks = def.MaxMissingChecks
	}
	if opts.DefaultPoll <= 0 {
		opts.DefaultPoll = def.DefaultPoll
	}
	if opts.ListRetryInitial <= 0 {
		opts.ListRetryInitial = def.ListRetryInitial
	}
	if opts.ListRetryMax <= 0 {
		opts.ListRetryMax = def.ListRetryMax
	}
	if opts.AddRetry.Max == 0 && opts.AddRetry.Delay == 0 {
		opts.AddRetry = def.AddRetry
	}
	if opts.RenameRetry.Max == 0 && opts.RenameRetry.Delay == 0 {
		opts.RenameRetry = def.RenameRetry
	}
	return opts
}

// Stats 反映当前流水线运行期与数据库各状态快照。
type Stats struct {
	ByStatus      map[model.TorrentStatus]int64
	Adding        int
	Watching      int
	OccupiedSlots int
	Renaming      int
}

type inflightEntry struct {
	stage  string
	cancel context.CancelFunc
	done   chan struct{}
}

// Pipeline 种子处理流水线总协调器。
type Pipeline struct {
	db         *database.DB
	downloader *download.DownloadClient
	opts       Options

	renameFn func(ctx context.Context, torrent *model.Torrent, anime *model.Anime) error
	notifyFn func(ctx context.Context, torrent *model.Torrent, anime *model.Anime)

	// mu 仅保护 runCtx、closed 与 inFlight 表，不嵌套 watcher.mu 或任何 I/O
	mu       sync.Mutex
	runCtx   context.Context
	closed   bool
	inFlight map[string]*inflightEntry

	dispatchWake chan struct{}
	renameWake   chan struct{}

	watcher *downloadWatcher
	wg      sync.WaitGroup
}

// New 创建种子流水线实例（需调用 Start(ctx) 绑定父上下文并恢复未完成任务后开始工作）。
func New(db *database.DB, dl *download.DownloadClient, renamer *rename.Renamer, opts Options) *Pipeline {
	opts = normalizeOptions(opts)
	p := &Pipeline{
		db:           db,
		downloader:   dl,
		opts:         opts,
		inFlight:     make(map[string]*inflightEntry),
		dispatchWake: make(chan struct{}, 1),
		renameWake:   make(chan struct{}, 1),
	}
	if renamer != nil {
		p.renameFn = renamer.Rename
		p.notifyFn = renamer.NotifyDownloaded
	}
	p.watcher = newDownloadWatcher(
		db,
		dl,
		opts,
		p.wakeDispatch,
		p.wakeRename,
		p.notifyCompletedAsync,
	)
	return p
}

// Start 绑定父上下文、从数据库恢复未完成的 downloading 种子并启动三个阶段循环。
// 返回时流水线已就绪；若 ctx 已取消、已启动或已关闭则安全忽略。
func (p *Pipeline) Start(ctx context.Context) {
	p.mu.Lock()
	if p.closed || p.runCtx != nil {
		p.mu.Unlock()
		return
	}
	if ctx.Err() != nil {
		p.closed = true
		p.mu.Unlock()
		return
	}

	// 启动 Dispatcher 前先同步恢复所有 downloading 种子到 watcher，
	// 确保初始下载槽位占用计数准确，避免重启后超发新下载任务。
	if err := p.recoverDownloading(ctx); err != nil {
		slog.Error("[pipeline] 恢复下载中种子失败", "error", err)
	}

	p.runCtx = ctx
	p.wg.Go(func() {
		p.watcher.run(ctx)
	})
	p.wg.Go(func() {
		p.runDispatcher(ctx)
	})
	p.wg.Go(func() {
		p.runRenamer(ctx)
	})
	p.mu.Unlock()

	slog.Info("[pipeline] 种子流水线已启动",
		"maxDownload", p.opts.MaxDownload,
		"maxRename", p.opts.MaxRename,
		"renameEnabled", p.opts.RenameEnabled,
		"recoveredDownloading", p.watcher.Count())
}

// Wait 标记流水线关闭并阻塞等待全部循环与在途任务协程安全退出。
// 调用方应在取消 Start(ctx) 传入的父 ctx 后调用 Wait()。
func (p *Pipeline) Wait() {
	p.mu.Lock()
	p.closed = true
	for _, entry := range p.inFlight {
		entry.cancel()
	}
	p.mu.Unlock()

	p.wg.Wait()
	slog.Info("[pipeline] 种子流水线已停止")
}

// Enqueue 将新发现的种子以 pending 状态幂等入库并唤醒推下载调度。
// 若同 link 种子已存在则返回 (false, nil)。
func (p *Pipeline) Enqueue(ctx context.Context, torrent *model.Torrent) (bool, error) {
	if torrent == nil || torrent.Link == "" {
		return false, errors.New("[pipeline] 种子或链接为空")
	}
	if torrent.Anime != nil && torrent.AnimeID == nil && torrent.Anime.ID > 0 {
		torrent.AnimeID = model.UintPtr(torrent.Anime.ID)
	}
	if torrent.Subscription != nil && torrent.SubscriptionID == nil && torrent.Subscription.ID > 0 {
		torrent.SubscriptionID = model.UintPtr(torrent.Subscription.ID)
	}
	torrent.Status = model.TorrentPending

	created, err := p.db.Torrent.CreateIfNotExists(ctx, torrent)
	if err != nil {
		return false, err
	}
	if created {
		p.wakeDispatch()
	}
	return created, nil
}

// SubmitManual 手动提交单个种子下载（供 WebUI 手动下载按钮使用）：
//   - 新种子：入库为 pending 并唤醒推送；
//   - 已存在且为 failed / disabled：按失败阶段重置（重命名失败直接回 downloaded，其余回 pending）并唤醒；
//   - 已存在且为 pending：立即唤醒推送；
//   - 已在下载/重命名/已完成：幂等返回 nil。
func (p *Pipeline) SubmitManual(ctx context.Context, torrent *model.Torrent) error {
	if torrent == nil || torrent.Link == "" {
		return errors.New("[pipeline] 种子或链接为空")
	}
	if torrent.Anime != nil && torrent.AnimeID == nil && torrent.Anime.ID > 0 {
		torrent.AnimeID = model.UintPtr(torrent.Anime.ID)
	}
	if torrent.Subscription != nil && torrent.SubscriptionID == nil && torrent.Subscription.ID > 0 {
		torrent.SubscriptionID = model.UintPtr(torrent.Subscription.ID)
	}

	existing, err := p.db.Torrent.GetByURL(ctx, torrent.Link)
	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			return fmt.Errorf("[pipeline] 查询种子失败: %w", err)
		}
		_, createErr := p.Enqueue(ctx, torrent)
		return createErr
	}

	switch existing.Status {
	case model.TorrentPending:
		p.wakeDispatch()
		return nil
	case model.TorrentFailed:
		return p.Retry(ctx, existing.Link)
	case model.TorrentDisabled:
		updated, err := p.db.Torrent.ResetStatus(ctx, existing.Link, model.TorrentDisabled, model.TorrentPending, true)
		if err != nil {
			return err
		}
		if updated {
			p.wakeDispatch()
		}
		return nil
	default:
		// downloading / downloaded / completed 均已处理中或已完成
		return nil
	}
}

// Retry 精准重试失败种子：
//   - failed_stage == "renaming" 且已有 download_uid -> 直接切回 downloaded 重试重命名，无需重新下载；
//   - 其他阶段失败 -> 清空下载信息并切回 pending 重新推送下载。
func (p *Pipeline) Retry(ctx context.Context, link string) error {
	existing, err := p.db.Torrent.GetByURL(ctx, link)
	if err != nil {
		return err
	}
	if existing.Status != model.TorrentFailed {
		return fmt.Errorf("[pipeline] 种子当前状态为 %s，无需重试", existing.Status)
	}

	if existing.FailedStage == model.StageRenaming && existing.DownloadUID != "" {
		updated, err := p.db.Torrent.ResetStatus(ctx, link, model.TorrentFailed, model.TorrentDownloaded, false)
		if err != nil {
			return err
		}
		if updated {
			p.wakeRename()
		}
		return nil
	}

	updated, err := p.db.Torrent.ResetStatus(ctx, link, model.TorrentFailed, model.TorrentPending, true)
	if err != nil {
		return err
	}
	if updated {
		p.wakeDispatch()
	}
	return nil
}

// Cancel 取消指定 link 的在途任务（Add / Rename / Downloading 监控），并等待在途协程安全退出。
func (p *Pipeline) Cancel(ctx context.Context, link string) {
	p.mu.Lock()
	entry, ok := p.inFlight[link]
	if ok {
		entry.cancel()
	}
	p.mu.Unlock()

	if ok {
		select {
		case <-entry.done:
		case <-ctx.Done():
		}
	}

	// 在 in-flight 协程退出后再摘除 watcher，避免 execAdd 刚完成又重新加入 watcher
	if p.watcher.Remove(link) {
		p.wakeDispatch()
	}
}

// CancelByAnimeIDs 取消指定番剧季集合关联的全部在途种子任务。
func (p *Pipeline) CancelByAnimeIDs(ctx context.Context, ids []uint) {
	if len(ids) == 0 {
		return
	}
	torrents, err := p.db.Torrent.ListByAnimeIDs(ctx, ids)
	if err != nil {
		slog.Warn("[pipeline] 查询番剧关联种子以取消任务失败", "ids", ids, "error", err)
		return
	}
	for _, t := range torrents {
		p.Cancel(ctx, t.Link)
	}
}

// Disable 取消在途任务并将种子标记为 disabled（不存在时直接创建 disabled 占位记录）。
func (p *Pipeline) Disable(ctx context.Context, torrent *model.Torrent) error {
	if torrent == nil || torrent.Link == "" {
		return errors.New("[pipeline] 种子链接不能为空")
	}
	p.Cancel(ctx, torrent.Link)

	existing, err := p.db.Torrent.GetByURL(ctx, torrent.Link)
	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			return err
		}
		t := &model.Torrent{
			Link:           torrent.Link,
			Name:           torrent.Name,
			AnimeID:        torrent.AnimeID,
			SubscriptionID: torrent.SubscriptionID,
			RSSID:          torrent.RSSID,
			Homepage:       torrent.Homepage,
			Status:         model.TorrentDisabled,
		}
		return p.db.Torrent.Update(ctx, t)
	}

	if existing.Name == "" && torrent.Name != "" {
		existing.Name = torrent.Name
	}
	if torrent.AnimeID != nil {
		existing.AnimeID = torrent.AnimeID
	}
	if torrent.SubscriptionID != nil {
		existing.SubscriptionID = torrent.SubscriptionID
	}
	existing.Status = model.TorrentDisabled
	existing.FailedStage = ""
	existing.ErrorMsg = ""
	return p.db.Torrent.Update(ctx, existing)
}

// Delete 取消在途任务，按需从下载器删除对应文件，最后删除数据库记录。
func (p *Pipeline) Delete(ctx context.Context, link string, deleteDownloader bool) error {
	existing, err := p.db.Torrent.GetByURL(ctx, link)
	if err != nil {
		return err
	}
	p.Cancel(ctx, link)

	if deleteDownloader && existing.DownloadUID != "" && p.downloader != nil {
		if err := p.downloader.Delete(ctx, []string{existing.DownloadUID}); err != nil {
			slog.Warn("[pipeline] 从下载器删除种子失败，仍继续删除数据库记录", "duid", existing.DownloadUID, "error", err)
		}
	}
	return p.db.Torrent.DeleteByURL(ctx, link)
}

// Stats 返回当前流水线的数据库各状态计数与运行期活跃指标。
func (p *Pipeline) Stats(ctx context.Context) (Stats, error) {
	byStatus, err := p.db.Torrent.CountByStatus(ctx)
	if err != nil {
		return Stats{}, err
	}
	watchingOccupied, _ := p.watcher.SlotUsage(time.Now(), p.opts.SlotTimeout)
	adding := p.countInFlight(model.StageAdding)
	return Stats{
		ByStatus:      byStatus,
		Adding:        adding,
		Watching:      p.watcher.Count(),
		OccupiedSlots: watchingOccupied + adding,
		Renaming:      p.countInFlight(model.StageRenaming),
	}, nil
}

func (p *Pipeline) recoverDownloading(ctx context.Context) error {
	downloading, err := p.db.Torrent.ListByStatusWithDetails(ctx, model.TorrentDownloading, 0)
	if err != nil {
		return err
	}
	for _, t := range downloading {
		if t.DownloadUID == "" {
			// 异常残缺记录（无 DUID），直接回退到 pending 重新推送
			if _, err := p.db.Torrent.ResetStatus(ctx, t.Link, model.TorrentDownloading, model.TorrentPending, true); err != nil {
				slog.Warn("[pipeline] 回退无 DUID 的 downloading 种子失败", "link", t.Link, "error", err)
			}
			continue
		}
		p.watcher.Add(t)
	}
	return nil
}

func (p *Pipeline) notifyCompletedAsync(t *model.Torrent) {
	if p.notifyFn == nil {
		return
	}
	p.mu.Lock()
	runCtx := p.runCtx
	closed := p.closed
	if closed || runCtx == nil || runCtx.Err() != nil {
		p.mu.Unlock()
		return
	}
	p.wg.Go(func() {
		p.notifyFn(runCtx, t, t.Anime)
	})
	p.mu.Unlock()
}

func (p *Pipeline) tryBeginInFlight(parentCtx context.Context, link, stage string) (context.Context, *inflightEntry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed || p.runCtx == nil || parentCtx.Err() != nil {
		return nil, nil, false
	}
	if _, exists := p.inFlight[link]; exists {
		return nil, nil, false
	}

	taskCtx, cancel := context.WithCancel(parentCtx)
	entry := &inflightEntry{
		stage:  stage,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	p.inFlight[link] = entry
	return taskCtx, entry, true
}

func (p *Pipeline) endInFlight(link string, entry *inflightEntry) {
	entry.cancel()
	p.mu.Lock()
	if p.inFlight[link] == entry {
		delete(p.inFlight, link)
	}
	p.mu.Unlock()
	close(entry.done)
}

func (p *Pipeline) isInFlight(link string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, exists := p.inFlight[link]
	return exists
}

// snapshotInFlight 返回当前所有 in-flight 种子链接的只读快照。
// 在查询数据库前先拍照，可防止在途协程刚提交完状态并移出 inFlight 时，
// 调度器拿着过期的数据库查询快照重复派发同一任务。
func (p *Pipeline) snapshotInFlight() map[string]struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	snap := make(map[string]struct{}, len(p.inFlight))
	for link := range p.inFlight {
		snap[link] = struct{}{}
	}
	return snap
}

func (p *Pipeline) countInFlight(stage string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, entry := range p.inFlight {
		if entry.stage == stage {
			n++
		}
	}
	return n
}

func (p *Pipeline) wakeDispatch() {
	notifyChan(p.dispatchWake)
}

func (p *Pipeline) wakeRename() {
	notifyChan(p.renameWake)
}

func notifyChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
