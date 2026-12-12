package refresh

import (
	"context"
	"log/slog"
	"time"
)

const defaultRefreshGap = 2 * time.Second

// Task 周期性刷新所有活跃 RSS 源的定时任务，实现 scheduler.Task 接口。
type Task struct {
	interval  time.Duration
	gap       time.Duration
	enabled   bool
	refresher *Refresher
	enqueuer  TorrentEnqueuer
}

// NewTask 创建 RSS 定时刷新任务。
func NewTask(interval time.Duration, refresher *Refresher, enqueuer TorrentEnqueuer) *Task {
	t := &Task{
		interval:  interval,
		gap:       defaultRefreshGap,
		enabled:   true,
		refresher: refresher,
		enqueuer:  enqueuer,
	}
	slog.Debug("[refresh] 创建 RSS 定时刷新任务", "间隔", t.interval)
	return t
}

// Name 返回任务名称。
func (t *Task) Name() string {
	return "RSS 刷新任务"
}

// Interval 返回执行间隔。
func (t *Task) Interval() time.Duration {
	return t.interval
}

// Enable 返回是否启用。
func (t *Task) Enable() bool {
	return t.enabled
}

// Run 执行一轮全量活跃 RSS 刷新。
func (t *Task) Run(ctx context.Context) error {
	return t.refresher.RefreshAll(ctx, t.enqueuer, t.gap)
}
