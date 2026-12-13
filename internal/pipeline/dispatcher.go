package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

// runDispatcher 负责将数据库中处于 pending 状态的种子按下载容量背压推送到下载器。
// 无需为排队中的种子创建 goroutine 或维护信号量租约：
//   - 容量占用直接由 watcher 中未超时的 downloading 数量 + 当前正在 Add 的数量计算；
//   - 槽位满且仍有 pending 种子时，仅使用单个定时器等待最早到期的下载槽位让位。
func (p *Pipeline) runDispatcher(ctx context.Context) {
	var (
		slotTimer   *time.Timer
		slotTimerCh <-chan time.Time
	)

	stopTimer := func() {
		if slotTimer != nil {
			slotTimer.Stop()
		}
		slotTimerCh = nil
	}
	defer stopTimer()

	resetTimer := func(d time.Duration) {
		d = max(d, 0)
		if slotTimer == nil {
			slotTimer = time.NewTimer(d)
		} else {
			slotTimer.Reset(d)
		}
		slotTimerCh = slotTimer.C
	}

	dispatch := func() {
		nextSlotCheck := p.dispatchPending(ctx)
		if nextSlotCheck > 0 {
			resetTimer(nextSlotCheck)
		} else {
			stopTimer()
		}
	}

	// 启动时立即检查一次（接管 Recover 留下的 pending 种子）
	dispatch()

	for {
		select {
		case <-ctx.Done():
			return
		case <-p.dispatchWake:
			dispatch()
		case <-slotTimerCh:
			slotTimerCh = nil
			dispatch()
		}
	}
}

// dispatchPending 根据当前可用下载槽位从数据库捞取待推送种子并启动 Add 协程。
// 若槽位已满且数据库中仍有待推送种子，返回距最早槽位超时让位的剩余时长。
func (p *Pipeline) dispatchPending(ctx context.Context) time.Duration {
	if ctx.Err() != nil {
		return 0
	}

	now := time.Now()
	// 先拍 inFlight 快照再查 DB，避免在途 Add 刚写完 downloading 并退出时被旧查询快照重复派发
	skip := p.snapshotInFlight()
	watchingOccupied, earliestExpiry := p.watcher.SlotUsage(now, p.opts.SlotTimeout)
	addingCount := p.countInFlight(model.StageAdding)
	occupied := watchingOccupied + addingCount
	available := p.opts.MaxDownload - occupied

	if available <= 0 {
		if p.hasPendingWaiting(ctx, skip) && !earliestExpiry.IsZero() {
			return max(time.Until(earliestExpiry), time.Millisecond)
		}
		return 0
	}

	// 多取 len(skip) 条，跳过当前已在执行中的记录，保证凑够 available 个可派发任务
	candidates, err := p.db.Torrent.ListByStatusWithDetails(ctx, model.TorrentPending, available+len(skip)+1)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("[pipeline] 查询待推送种子失败", "error", err)
		}
		return 0
	}

	dispatched := 0
	hasMorePending := false
	for _, t := range candidates {
		if _, inSkip := skip[t.Link]; inSkip {
			continue
		}
		if dispatched >= available {
			if !p.isInFlight(t.Link) {
				hasMorePending = true
				break
			}
			continue
		}
		taskCtx, entry, ok := p.tryBeginInFlight(ctx, t.Link, model.StageAdding)
		if !ok {
			continue
		}
		dispatched++
		torrent := t
		p.wg.Go(func() {
			p.execAdd(taskCtx, torrent, entry)
		})
	}

	if hasMorePending && !earliestExpiry.IsZero() {
		return max(time.Until(earliestExpiry), time.Millisecond)
	}
	return 0
}

func (p *Pipeline) hasPendingWaiting(ctx context.Context, skip map[string]struct{}) bool {
	candidates, err := p.db.Torrent.ListByStatusWithDetails(ctx, model.TorrentPending, len(skip)+1)
	if err != nil {
		return false
	}
	for _, t := range candidates {
		if _, inSkip := skip[t.Link]; inSkip {
			continue
		}
		if !p.isInFlight(t.Link) {
			return true
		}
	}
	return false
}

// execAdd 执行单个种子的下载推送与有限次暂时性错误重试。
func (p *Pipeline) execAdd(ctx context.Context, torrent *model.Torrent, entry *inflightEntry) {
	defer func() {
		p.endInFlight(torrent.Link, entry)
		p.wakeDispatch()
	}()

	anime := torrent.Anime
	if anime == nil && torrent.AnimeID != nil {
		loaded, err := p.db.Anime.GetByID(ctx, *torrent.AnimeID)
		if err == nil {
			anime = loaded
			torrent.Anime = loaded
		} else if !errors.Is(err, apperrors.ErrNotFound) && ctx.Err() == nil {
			slog.Warn("[pipeline] 补查种子关联番剧失败", "torrent", torrent.Name, "anime_id", *torrent.AnimeID, "error", err)
		}
	}
	if torrent.Subscription == nil && torrent.SubscriptionID != nil {
		if loadedSub, err := p.db.Subscription.GetByID(ctx, *torrent.SubscriptionID); err == nil {
			torrent.Subscription = loadedSub
		}
	}
	if anime == nil {
		errMsg := fmt.Sprintf("missing anime metadata for torrent %s", torrent.Name)
		slog.Error("[pipeline] 推送下载失败：缺少关联番剧信息", "torrent", torrent.Name, "link", torrent.Link)
		if _, err := p.db.Torrent.MarkFailed(ctx, torrent.Link, model.TorrentPending, model.StageAdding, errMsg); err != nil && ctx.Err() == nil {
			slog.Error("[pipeline] 标记推送失败状态出错", "torrent", torrent.Name, "error", err)
		}
		return
	}

	savePath := torrent.EffectiveSavePath()
	var hash string
	err := retryDo(ctx, p.opts.AddRetry, "add torrent", torrent.Name, func(callCtx context.Context) error {
		var addErr error
		hash, addErr = p.downloader.Add(callCtx, torrent.Link, savePath)
		return addErr
	})
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		slog.Debug("[pipeline] 推送下载任务已取消", "torrent", torrent.Name)
		return
	}
	if err != nil {
		slog.Error("[pipeline] 推送下载失败", "torrent", torrent.Name, "error", err)
		if _, dbErr := p.db.Torrent.MarkFailed(ctx, torrent.Link, model.TorrentPending, model.StageAdding, err.Error()); dbErr != nil && ctx.Err() == nil {
			slog.Error("[pipeline] 写入推送失败状态出错", "torrent", torrent.Name, "error", dbErr)
		}
		return
	}

	now := time.Now()
	updated, dbErr := p.db.Torrent.MarkDownloading(ctx, torrent.Link, hash, now)
	if dbErr != nil {
		if ctx.Err() == nil {
			slog.Error("[pipeline] 写入下载中状态出错", "torrent", torrent.Name, "duid", hash, "error", dbErr)
		}
		return
	}
	if !updated {
		// 中途已被用户删除或禁用，不再进入下载监控
		slog.Debug("[pipeline] 种子状态已变更，跳过进入下载监控", "torrent", torrent.Name, "link", torrent.Link)
		return
	}

	torrent.DownloadUID = hash
	torrent.PushedAt = &now
	torrent.Status = model.TorrentDownloading
	slog.Debug("[pipeline] 添加下载成功", "torrent", torrent.Name, "duid", hash)
	p.watcher.Add(torrent)
}
