package taskrunner

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// slotLease 表示一个下载流水线槽位的租约。
// 通过 sync.Once 保证槽位只会被释放一次（无论是离开下载阶段、取消任务，还是超过 slotTimeout 自动释放）。
type slotLease struct {
	sem   chan struct{}
	once  sync.Once
	timer *time.Timer
}

// acquireDownloadSlot 申请一个下载槽位并返回对应租约。
// 若在等待槽位期间 ctx 被取消，返回 (nil, false)。
// 租约到期后会自动归还信号量令牌让其他任务进入下载，当前任务自身不被中断。
func (r *TaskRunner) acquireDownloadSlot(ctx context.Context, torrentName string) (*slotLease, bool) {
	select {
	case r.downloadSem <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}

	lease := &slotLease{sem: r.downloadSem}
	if r.slotTimeout > 0 {
		timeout := r.slotTimeout
		// AfterFunc 回调仅访问已初始化完成的 lease.once 与 lease.sem，
		// lease.timer 仅由当前任务协程在 Release 中访问，无并发读写竞态。
		lease.timer = time.AfterFunc(timeout, func() {
			lease.once.Do(func() {
				<-lease.sem
				slog.Info("[taskrunner] 下载槽位超时，释放槽位",
					"torrent", torrentName,
					"timeout", timeout)
			})
		})
	}
	return lease, true
}

// Release 主动归还下载槽位并停止超时定时器；重复调用或对 nil 调用均安全无副作用。
func (l *slotLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.timer != nil {
			l.timer.Stop()
		}
		<-l.sem
	})
}
