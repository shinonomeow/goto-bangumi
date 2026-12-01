package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type stubTask struct {
	name     string
	interval time.Duration
	enabled  bool
	run      func(ctx context.Context) error
}

func (t *stubTask) Name() string                  { return t.name }
func (t *stubTask) Interval() time.Duration       { return t.interval }
func (t *stubTask) Enable() bool                  { return t.enabled }
func (t *stubTask) Run(ctx context.Context) error { return t.run(ctx) }

func TestSchedulerRunWaitsForInFlightTaskOnCancel(t *testing.T) {
	s := New()
	started := make(chan struct{})
	var exited atomic.Bool

	s.AddTask(&stubTask{
		name:     "test-task",
		interval: time.Hour,
		enabled:  true,
		run: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			exited.Store(true)
			return ctx.Err()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("task did not start")
	}

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler.Run did not exit after cancel")
	}

	if !exited.Load() {
		t.Fatal("scheduler.Run returned before in-flight task exited")
	}
}
