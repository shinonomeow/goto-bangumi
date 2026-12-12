package refresh

import (
	"context"
	"errors"
	"testing"
	"time"

	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/rss"
)

func TestTask_MetadataAndRun(t *testing.T) {
	t.Parallel()

	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 写入一个启用源和一个禁用源：只有启用源会被刷新
	activeRSS := &model.RSSItem{
		Name:    "败犬女主",
		Link:    "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370",
		Enabled: true,
	}
	disabledRSS := &model.RSSItem{
		Name:    "已禁用源",
		Link:    "https://mikanani.me/RSS/MyBangumi?token=test",
		Enabled: false,
	}
	if err := db.RSS.Create(context.Background(), activeRSS); err != nil {
		t.Fatalf("create active rss: %v", err)
	}
	if err := db.RSS.Create(context.Background(), disabledRSS); err != nil {
		t.Fatalf("create disabled rss: %v", err)
	}
	if err := db.RSS.SetEnabled(context.Background(), disabledRSS.ID, false); err != nil {
		t.Fatalf("disable rss: %v", err)
	}

	r := New(db, nil, rss.NewClient(network.Default()))
	enqueuer := &stubEnqueuer{db: db}
	task := NewTask(10*time.Minute, r, enqueuer)
	task.gap = 0

	if task.Name() == "" {
		t.Error("Task.Name() should not be empty")
	}
	if task.Interval() != 10*time.Minute {
		t.Errorf("Task.Interval() = %v, want 10m", task.Interval())
	}
	if !task.Enable() {
		t.Error("Task.Enable() = false, want true")
	}

	if err := task.Run(context.Background()); err != nil {
		t.Fatalf("Task.Run() error = %v", err)
	}

	bangumis, err := db.Bangumi.List()
	if err != nil {
		t.Fatalf("list bangumis: %v", err)
	}
	if len(bangumis) != 1 || bangumis[0].OfficialTitle != "败犬女主太多了！" {
		t.Fatalf("got %d bangumis (%+v), want only 败犬女主太多了！ from active RSS", len(bangumis), bangumis)
	}
	if len(enqueuer.enqueued) == 0 {
		t.Error("expected active RSS torrents to be enqueued")
	}
}

func TestRefresher_RefreshAll_CancelDuringGap(t *testing.T) {
	t.Parallel()

	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, item := range []*model.RSSItem{
		{Name: "源1", Link: "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370", Enabled: true},
		{Name: "源2", Link: "https://mikanani.me/RSS/MyBangumi?token=test", Enabled: true},
	} {
		if err := db.RSS.Create(context.Background(), item); err != nil {
			t.Fatalf("create rss: %v", err)
		}
	}

	r := New(db, nil, rss.NewClient(network.Default()))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// 设置较长间隔，验证等待期间 ctx 取消能及时返回而非阻塞
	err = r.RefreshAll(ctx, &stubEnqueuer{db: db}, 5*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("RefreshAll() error = %v, want context cancellation error", err)
	}
}
