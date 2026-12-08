package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
)

const qbInfiniteETA = 8640000

// watchEntry 记录单个正在下载监控中的种子及其连续缺失次数。
// torrent.PushedAt 在加入后保持只读，供 SlotUsage 在持锁下安全读取；
// missingCount 与 torrent.DownloadUID 仅在 watcher 单协程事件循环中读写。
type watchEntry struct {
	torrent      *model.Torrent
	missingCount int
}

// downloadWatcher 管理所有处于 downloading 状态种子的全局单协程批量轮询。
//
// 设计要点：
//   - 无监控任务时完全休眠（0 请求）；
//   - 新任务加入时按 BatchDebounce 防抖凑批；
//   - 每轮仅调用一次 ListTorrents 统一结算，兼容 Hybrid 种子主 Hash 修正与 115 秒传单轮直推；
//   - ListTorrents 遇到暂时性错误（ErrTransient）时按指数退避持续重试，不误杀正在下载的种子，
//     由各任务自身的 DownloadTimeout（基于持久化 PushedAt）统一兜底；
//   - 遇到不可重试错误（如鉴权失效 ErrConfig）时记录错误并停止轮询，保持数据库 downloading 状态不变，
//     待用户修复配置重载后由 Recover 自动接管。
type downloadWatcher struct {
	db   *database.DB
	dl   *download.DownloadClient
	opts Options

	onSlotFreed         func()
	onNeedRename        func()
	onCompletedNoRename func(t *model.Torrent)

	mu         sync.Mutex
	watching   map[string]*watchEntry
	addWake    chan struct{}
	removeWake chan struct{}
}

func newDownloadWatcher(
	db *database.DB,
	dl *download.DownloadClient,
	opts Options,
	onSlotFreed func(),
	onNeedRename func(),
	onCompletedNoRename func(t *model.Torrent),
) *downloadWatcher {
	return &downloadWatcher{
		db:                  db,
		dl:                  dl,
		opts:                opts,
		onSlotFreed:         onSlotFreed,
		onNeedRename:        onNeedRename,
		onCompletedNoRename: onCompletedNoRename,
		watching:            make(map[string]*watchEntry),
		addWake:             make(chan struct{}, 1),
		removeWake:          make(chan struct{}, 1),
	}
}

// Add 将处于 downloading 状态的种子加入批量监控并唤醒防抖定时器。
func (w *downloadWatcher) Add(t *model.Torrent) {
	if t == nil {
		return
	}
	w.mu.Lock()
	w.watching[t.Link] = &watchEntry{torrent: t}
	w.mu.Unlock()
	notifyChan(w.addWake)
}

// Remove 从批量监控中摘除指定种子（用于取消、删除、禁用）。
func (w *downloadWatcher) Remove(link string) bool {
	w.mu.Lock()
	_, existed := w.watching[link]
	delete(w.watching, link)
	w.mu.Unlock()
	if existed {
		notifyChan(w.removeWake)
	}
	return existed
}

// Count 返回当前处于下载监控中的种子总数。
func (w *downloadWatcher) Count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.watching)
}

// SlotUsage 统计当前仍占用下载槽位的任务数（未超过 slotTimeout 的 downloading 任务），
// 并返回其中最早到期让位的时间点（若全部已超期或无占用则返回零值）。
func (w *downloadWatcher) SlotUsage(now time.Time, slotTimeout time.Duration) (occupied int, earliestExpiry time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, e := range w.watching {
		if slotTimeout <= 0 {
			occupied++
			continue
		}
		pushedAt := effectivePushedAt(e.torrent, now)
		expiry := pushedAt.Add(slotTimeout)
		if now.Before(expiry) {
			occupied++
			if earliestExpiry.IsZero() || expiry.Before(earliestExpiry) {
				earliestExpiry = expiry
			}
		}
	}
	return occupied, earliestExpiry
}

// run 启动下载监控单协程事件循环，直到 ctx 取消退出。
func (w *downloadWatcher) run(ctx context.Context) {
	var (
		timer         *time.Timer
		timerCh       <-chan time.Time
		nextFire      time.Time
		listFailCount int
	)

	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
		timerCh = nil
		nextFire = time.Time{}
	}
	defer stopTimer()

	resetTimer := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if timer == nil {
			timer = time.NewTimer(d)
		} else {
			timer.Reset(d)
		}
		timerCh = timer.C
		nextFire = time.Now().Add(d)
	}

	// 若启动恢复时已装载了 downloading 任务，按防抖窗口安排首次检查
	if w.Count() > 0 {
		resetTimer(w.opts.BatchDebounce)
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-w.addWake:
			if w.Count() == 0 {
				stopTimer()
				listFailCount = 0
				continue
			}
			if nextFire.IsZero() || time.Until(nextFire) > w.opts.BatchDebounce {
				resetTimer(w.opts.BatchDebounce)
			}

		case <-w.removeWake:
			if w.Count() == 0 {
				stopTimer()
				listFailCount = 0
			}

		case <-timerCh:
			timerCh = nil
			nextFire = time.Time{}
			if nextPoll := w.pollOnce(ctx, &listFailCount); nextPoll > 0 && w.Count() > 0 {
				resetTimer(nextPoll)
			}
		}
	}
}

// pollOnce 执行一轮批量检查与结算，返回下一轮轮询间隔（0 表示暂停/无需轮询）。
func (w *downloadWatcher) pollOnce(ctx context.Context, listFailCount *int) time.Duration {
	entries := w.snapshot()
	if len(entries) == 0 {
		return 0
	}

	now := time.Now()
	slotFreed := false
	needRename := false

	// 1. 先检查单任务总下载超时（基于持久化 PushedAt），确保即使下载器长期断网也能按时兜底失败。
	active := make([]*watchEntry, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return 0
		}
		if w.opts.DownloadTimeout > 0 && entry.torrent.PushedAt != nil && now.Sub(*entry.torrent.PushedAt) > w.opts.DownloadTimeout {
			elapsed := now.Sub(*entry.torrent.PushedAt).Round(time.Second)
			errMsg := fmt.Sprintf("download timeout after %s (duid=%s)", elapsed, entry.torrent.DownloadUID)
			if w.stillWatching(entry) {
				if _, err := w.db.Torrent.MarkFailed(ctx, entry.torrent.Link, model.TorrentDownloading, model.StageDownloading, errMsg); err != nil {
					slog.Error("[pipeline] 标记下载超时失败", "torrent", entry.torrent.Name, "error", err)
				} else {
					slog.Error("[pipeline] 种子下载超时", "torrent", entry.torrent.Name, "duid", entry.torrent.DownloadUID, "elapsed", elapsed)
				}
				if w.removeEntry(entry) {
					slotFreed = true
				}
			}
			continue
		}
		active = append(active, entry)
	}

	if len(active) == 0 {
		if slotFreed {
			w.onSlotFreed()
		}
		return 0
	}

	// 2. 统一拉取一次下载器全量列表
	torrents, err := w.dl.ListTorrents(ctx)
	if err != nil {
		if slotFreed {
			w.onSlotFreed()
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return 0
		}
		if apperrors.IsRetryable(err) {
			*listFailCount++
			delay := backoffDelay(w.opts.ListRetryInitial, w.opts.ListRetryMax, *listFailCount)
			slog.Warn("[pipeline] 获取下载器列表暂时性失败，退避重试",
				"attempt", *listFailCount,
				"retryIn", delay,
				"watching", len(active),
				"error", err)
			return delay
		}
		// 鉴权/配置等不可重试错误：不误杀在途 downloading 记录，停表等待用户修正配置重载
		slog.Error("[pipeline] 获取下载器列表遇到不可重试错误，暂停下载监控等待配置修复或重载",
			"watching", len(active),
			"error", err)
		return 0
	}

	*listFailCount = 0
	byHash := buildTorrentIndex(torrents)

	// 3. 逐个结算当前批次内的下载任务
	var minPoll time.Duration
	for _, entry := range active {
		if ctx.Err() != nil {
			return 0
		}
		if !w.stillWatching(entry) {
			continue
		}

		t := entry.torrent
		info := byHash[strings.ToLower(t.DownloadUID)]
		if info == nil {
			entry.missingCount++
			if entry.missingCount >= w.opts.MaxMissingChecks {
				errMsg := fmt.Sprintf("torrent missing from downloader after %d checks (duid=%s)", entry.missingCount, t.DownloadUID)
				if _, err := w.db.Torrent.MarkFailed(ctx, t.Link, model.TorrentDownloading, model.StageDownloading, errMsg); err != nil {
					slog.Error("[pipeline] 标记缺失种子失败", "torrent", t.Name, "error", err)
				} else {
					slog.Error("[pipeline] 种子持续未出现在下载器列表中，标记失败",
						"torrent", t.Name, "duid", t.DownloadUID, "checks", entry.missingCount)
				}
				if w.removeEntry(entry) {
					slotFreed = true
				}
				continue
			}
			slog.Debug("[pipeline] 种子暂未出现在下载器列表中，稍后重试",
				"torrent", t.Name, "duid", t.DownloadUID, "attempt", entry.missingCount)
			minPoll = minPositive(minPoll, w.opts.MissingInterval)
			continue
		}

		entry.missingCount = 0

		// 若下载器认定的主 Hash 与 Add 时记录的不同（如 qBittorrent Hybrid 种子取截断 v2），同步修正
		if !strings.EqualFold(info.Hash, t.DownloadUID) {
			updated, err := w.db.Torrent.UpdateDownloadUID(ctx, t.Link, info.Hash)
			if err != nil {
				slog.Error("[pipeline] 修正下载器主 DUID 失败", "torrent", t.Name, "duid", info.Hash, "error", err)
				minPoll = minPositive(minPoll, w.opts.DefaultPoll)
				continue
			}
			if !updated {
				// 状态已被外部变更（如删除/禁用），摘除监控
				if w.removeEntry(entry) {
					slotFreed = true
				}
				continue
			}
			t.DownloadUID = info.Hash
			slog.Debug("[pipeline] 修正下载器主 DUID", "torrent", t.Name, "duid", info.Hash)
		}

		switch info.Status {
		case download.DownloadStatusCompleted:
			if w.opts.RenameEnabled {
				updated, err := w.db.Torrent.MarkDownloaded(ctx, t.Link)
				if err != nil {
					slog.Error("[pipeline] 更新种子为已下载失败", "torrent", t.Name, "error", err)
					minPoll = minPositive(minPoll, w.opts.DefaultPoll)
					continue
				}
				if w.removeEntry(entry) {
					slotFreed = true
				}
				if updated {
					t.Status = model.TorrentDownloaded
					needRename = true
					slog.Info("[pipeline] 下载完成，进入重命名队列", "torrent", t.Name, "duid", t.DownloadUID)
				}
			} else {
				updated, err := w.db.Torrent.MarkCompleted(ctx, t.Link, model.TorrentDownloading)
				if err != nil {
					slog.Error("[pipeline] 更新种子为已完成失败", "torrent", t.Name, "error", err)
					minPoll = minPositive(minPoll, w.opts.DefaultPoll)
					continue
				}
				if w.removeEntry(entry) {
					slotFreed = true
				}
				if updated {
					t.Status = model.TorrentCompleted
					slog.Info("[pipeline] 下载完成（已关闭重命名，直接完成并通知）", "torrent", t.Name, "duid", t.DownloadUID)
					if w.onCompletedNoRename != nil {
						w.onCompletedNoRename(t)
					}
				}
			}

		case download.DownloadStatusError:
			errMsg := fmt.Sprintf("download failed in downloader (duid=%s)", t.DownloadUID)
			if _, err := w.db.Torrent.MarkFailed(ctx, t.Link, model.TorrentDownloading, model.StageDownloading, errMsg); err != nil {
				slog.Error("[pipeline] 标记下载异常失败", "torrent", t.Name, "error", err)
			} else {
				slog.Error("[pipeline] 下载器报告种子下载异常", "torrent", t.Name, "duid", t.DownloadUID)
			}
			if w.removeEntry(entry) {
				slotFreed = true
			}

		default:
			interval := pollIntervalForETA(info.ETA, w.opts.DefaultPoll)
			slog.Debug("[pipeline] 种子下载中，等待下次批量检查",
				"torrent", t.Name, "eta", info.ETA, "interval", interval)
			minPoll = minPositive(minPoll, interval)
		}
	}

	if slotFreed {
		w.onSlotFreed()
	}
	if needRename {
		w.onNeedRename()
	}
	return minPoll
}

func (w *downloadWatcher) snapshot() []*watchEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := make([]*watchEntry, 0, len(w.watching))
	for _, e := range w.watching {
		list = append(list, e)
	}
	return list
}

func (w *downloadWatcher) stillWatching(entry *watchEntry) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watching[entry.torrent.Link] == entry
}

func (w *downloadWatcher) removeEntry(entry *watchEntry) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.watching[entry.torrent.Link] == entry {
		delete(w.watching, entry.torrent.Link)
		return true
	}
	return false
}

// buildTorrentIndex 将下载器返回的列表按 Hash 与 InfoHashV1 建小写索引，
// 命中后始终通过 info.Hash 获取下载器认定的真实主键（兼容 qBittorrent 对 Hybrid 种子取截断 v2 为主键的情况）。
func buildTorrentIndex(torrents []*download.TorrentDownloadInfo) map[string]*download.TorrentDownloadInfo {
	index := make(map[string]*download.TorrentDownloadInfo, len(torrents)*2)
	for _, item := range torrents {
		if h := strings.ToLower(item.Hash); h != "" {
			index[h] = item
		}
		if v1 := strings.ToLower(item.InfoHashV1); v1 != "" {
			index[v1] = item
		}
	}
	return index
}

// pollIntervalForETA 根据 ETA 计算检查间隔；无有效 ETA 时回退默认值。
func pollIntervalForETA(eta int, defaultPoll time.Duration) time.Duration {
	if eta <= 0 || eta >= qbInfiniteETA {
		return defaultPoll
	}
	switch {
	case eta < 60:
		return 10 * time.Second
	case eta < 300:
		return 30 * time.Second
	case eta < 1800:
		return 120 * time.Second
	default:
		return 300 * time.Second
	}
}

func backoffDelay(initial, maxDelay time.Duration, attempt int) time.Duration {
	if initial <= 0 {
		initial = 15 * time.Second
	}
	if maxDelay < initial {
		maxDelay = initial
	}
	d := initial
	for i := 1; i < attempt && d < maxDelay; i++ {
		d *= 2
		if d > maxDelay {
			d = maxDelay
		}
	}
	return d
}

func minPositive(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if b < a {
		return b
	}
	return a
}

func effectivePushedAt(t *model.Torrent, fallback time.Time) time.Time {
	if t != nil && t.PushedAt != nil && !t.PushedAt.IsZero() {
		return *t.PushedAt
	}
	return fallback
}
