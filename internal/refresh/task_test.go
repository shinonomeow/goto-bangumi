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
	activeRSS := &model.RSSFeed{
		Name:    "败犬女主",
		URL:     "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370",
		Enabled: true,
	}
	disabledRSS := &model.RSSFeed{
		Name:    "已禁用源",
		URL:     "https://mikanani.me/RSS/MyBangumi?token=test",
		Enabled: true,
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

	animes, err := db.Anime.List(context.Background())
	if err != nil {
		t.Fatalf("list animes: %v", err)
	}
	if len(animes) != 1 || animes[0].Title != "败犬女主太多了！" {
		t.Fatalf("got %d animes (%+v), want only 败犬女主太多了！ from active RSS", len(animes), animes)
	}
	if len(enqueuer.enqueued) == 0 {
		t.Error("expected active RSS torrents to be enqueued")
	}
}

func TestRefresher_RefreshAll_ContextCanceled(t *testing.T) {
	t.Parallel()

	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, item := range []*model.RSSFeed{
		{Name: "源1", URL: "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370", Enabled: true},
		{Name: "源2", URL: "https://mikanani.me/RSS/MyBangumi?token=test", Enabled: true},
	} {
		if err := db.RSS.Create(context.Background(), item); err != nil {
			t.Fatalf("create rss: %v", err)
		}
	}

	r := New(db, nil, rss.NewClient(network.Default()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = r.RefreshAll(ctx, &stubEnqueuer{db: db})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RefreshAll() error = %v, want context.Canceled", err)
	}
}
