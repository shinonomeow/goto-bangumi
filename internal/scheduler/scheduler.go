// Package scheduler 提供定时任务调度功能
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Task 定时任务接口
type Task interface {
	// Name 任务名称
	Name() string
	// Interval 执行间隔
	Interval() time.Duration
	// Run 执行任务
	Run(ctx context.Context) error
	// Enable 是否启用
	Enable() bool
}

// Scheduler 调度器
type Scheduler struct {
	tasks []Task
}

// New 创建新的调度器
func New() *Scheduler {
	return &Scheduler{
		tasks: make([]Task, 0),
	}
}

// AddTask 添加任务
func (s *Scheduler) AddTask(task Task) {
	if task.Enable() {
		s.tasks = append(s.tasks, task)
		slog.Info("添加定时任务", "任务名称", task.Name(), "执行间隔", task.Interval())
	} else {
		slog.Debug("跳过禁用的任务", "任务名称", task.Name())
	}
}

// Run 启动调度器并阻塞运行，直到 ctx 被取消且所有正在执行的定时任务退出
func (s *Scheduler) Run(ctx context.Context) {
	if len(s.tasks) == 0 {
		slog.Warn("没有可执行的定时任务")
		return
	}

	slog.Info("启动调度器", "任务数量", len(s.tasks))

	var wg sync.WaitGroup
	for _, task := range s.tasks {
		wg.Go(func() {
			s.runTask(ctx, task)
		})
	}
	wg.Wait()
	slog.Info("调度器已停止")
}

// runTask 运行单个任务
func (s *Scheduler) runTask(ctx context.Context, task Task) {
	ticker := time.NewTicker(task.Interval())
	defer ticker.Stop()

	// 首次立即执行一次
	if ctx.Err() == nil {
		slog.Debug("执行定时任务", "任务名称", task.Name())
		if err := task.Run(ctx); err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				slog.Info("定时任务已停止", "任务名称", task.Name())
				return
			}
			slog.Error("定时任务执行失败", "任务名称", task.Name(), "错误", err)
		}
	}

	// 定时执行
	for {
		select {
		case <-ctx.Done():
			slog.Info("定时任务已停止", "任务名称", task.Name())
			return
		case <-ticker.C:
			slog.Info("执行定时任务", "任务名称", task.Name())
			if err := task.Run(ctx); err != nil {
				if errors.Is(err, context.Canceled) || ctx.Err() != nil {
					slog.Info("定时任务已停止", "任务名称", task.Name())
					return
				}
				slog.Error("定时任务执行失败", "任务名称", task.Name(), "错误", err)
			}
		}
	}
}
