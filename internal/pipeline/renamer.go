package pipeline

import (
	"context"
	"errors"
	"log/slog"

	"goto-bangumi/internal/model"
)

// runRenamer 负责消费数据库中处于 downloaded 状态的种子，在 MaxRename 并发上限内执行重命名与通知。
func (p *Pipeline) runRenamer(ctx context.Context) {
	// 启动时立即检查一次（接管 Recover 留下的已下载未重命名种子）
	p.dispatchRenames(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-p.renameWake:
			p.dispatchRenames(ctx)
		}
	}
}

func (p *Pipeline) dispatchRenames(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	// 先拍 inFlight 快照再查 DB，避免在途 Rename 刚写完 completed 并退出时被旧查询快照重复派发
	skip := p.snapshotInFlight()
	inFlight := p.countInFlight(model.StageRenaming)
	available := p.opts.MaxRename - inFlight
	if available <= 0 {
		return
	}

	candidates, err := p.db.Torrent.ListByStatusWithBangumi(ctx, model.TorrentDownloaded, available+len(skip))
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("[pipeline] 查询待重命名种子失败", "error", err)
		}
		return
	}

	started := 0
	for _, t := range candidates {
		if _, inSkip := skip[t.Link]; inSkip {
			continue
		}
		if started >= available {
			break
		}
		taskCtx, entry, ok := p.tryBeginInFlight(ctx, t.Link, model.StageRenaming)
		if !ok {
			continue
		}
		started++
		torrent := t
		p.wg.Go(func() {
			p.execRename(taskCtx, torrent, entry)
		})
	}
}

// execRename 执行单个种子的重命名与通知；严格在重命名成功返回 nil 后才 CAS 标记 completed。
func (p *Pipeline) execRename(ctx context.Context, torrent *model.Torrent, entry *inflightEntry) {
	defer func() {
		p.endInFlight(torrent.Link, entry)
		p.wakeRename()
	}()

	bangumiName := ""
	if torrent.Bangumi != nil {
		bangumiName = torrent.Bangumi.OfficialTitle
	}
	slog.Info("[pipeline] 开始重命名", "torrent", torrent.Name, "bangumi", bangumiName)

	err := retryDo(ctx, p.opts.RenameRetry, "rename", torrent.Name, func(callCtx context.Context) error {
		if p.renameFn == nil {
			return nil
		}
		return p.renameFn(callCtx, torrent, torrent.Bangumi)
	})
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		slog.Debug("[pipeline] 重命名任务已取消", "torrent", torrent.Name)
		return
	}
	if err != nil {
		slog.Error("[pipeline] 重命名失败", "torrent", torrent.Name, "error", err)
		if _, dbErr := p.db.Torrent.MarkFailed(ctx, torrent.Link, model.TorrentDownloaded, model.StageRenaming, err.Error()); dbErr != nil && ctx.Err() == nil {
			slog.Error("[pipeline] 写入重命名失败状态出错", "torrent", torrent.Name, "error", dbErr)
		}
		return
	}

	updated, dbErr := p.db.Torrent.MarkCompleted(ctx, torrent.Link, model.TorrentDownloaded)
	if dbErr != nil {
		if ctx.Err() == nil {
			slog.Error("[pipeline] 更新种子已完成状态出错", "torrent", torrent.Name, "error", dbErr)
		}
		return
	}
	if updated {
		slog.Info("[pipeline] 重命名完成", "torrent", torrent.Name)
	}
}
