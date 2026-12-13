package refresh

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

type stubEnqueuer struct {
	db       *database.DB
	enqueued []*model.Torrent
}

func (s *stubEnqueuer) Enqueue(ctx context.Context, torrent *model.Torrent) (bool, error) {
	created, err := s.db.Torrent.CreateIfNotExists(ctx, torrent)
	if err != nil {
		return false, err
	}
	if created {
		s.enqueued = append(s.enqueued, torrent)
	}
	return created, nil
}

func newRefreshTestDB(t *testing.T) *database.DB {
	t.Helper()
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestRefreshFeed_MyBangumiAggregateFlow 测试聚合订阅源单遍完成新番建档、跨源归并与种子入队。
func TestRefreshFeed_MyBangumiAggregateFlow(t *testing.T) {
	t.Parallel()
	db := newRefreshTestDB(t)
	ctx := context.Background()

	feed := &model.RSSFeed{
		Name:    "我的番组",
		URL:     "https://mikanani.me/RSS/MyBangumi?token=test",
		Enabled: true,
	}
	if err := db.RSS.Create(ctx, feed); err != nil {
		t.Fatalf("create rss: %v", err)
	}

	r := New(db, nil, rss.NewClient(network.Default()))
	enqueuer := &stubEnqueuer{db: db}
	r.RefreshFeed(ctx, feed, enqueuer)

	animes, err := db.Anime.List(ctx)
	if err != nil {
		t.Fatalf("查询番剧列表失败: %v", err)
	}

	expectedAnimes := map[string]struct {
		year    string
		season  int
		mikanID string
		tmdbID  string
	}{
		"弹珠汽水瓶里的千岁同学": {year: "2025", season: 1, mikanID: "3774", tmdbID: "261343"},
		"跨越种族与你相恋":    {year: "2025", season: 1, mikanID: "3749", tmdbID: "282662"},
		"桃源暗鬼":        {year: "2025", season: 1, mikanID: "3676", tmdbID: "253811"},
		"异世界四重奏":      {year: "2019", season: 3, mikanID: "3784", tmdbID: "87478"},
	}

	if len(animes) < 4 {
		t.Fatalf("期望至少创建 4 个番剧季，实际 %d 个", len(animes))
	}
	for _, a := range animes {
		exp, ok := expectedAnimes[a.Title]
		if !ok {
			continue
		}
		if a.Year != exp.year || a.Season != exp.season {
			t.Errorf("番剧 %q got (year=%s, season=%d), want (%s, %d)", a.Title, a.Year, a.Season, exp.year, exp.season)
		}
		if m := a.SourceByProvider(model.ProviderMikan); m == nil || m.ExternalID != exp.mikanID {
			t.Errorf("番剧 %q mikan source = %+v, want %s", a.Title, m, exp.mikanID)
		}
		if tm := a.SourceByProvider(model.ProviderTMDB); tm == nil || tm.ExternalID != exp.tmdbID {
			t.Errorf("番剧 %q tmdb source = %+v, want %s", a.Title, tm, exp.tmdbID)
		}
		if len(a.Subscriptions) == 0 {
			t.Errorf("番剧 %q 应自动创建至少 1 条追番规则", a.Title)
		}
	}

	// 验证 RSS 拉取状态已落库
	updatedFeed, err := db.RSS.GetByID(ctx, feed.ID)
	if err != nil || updatedFeed.LastFetchedAt == nil || updatedFeed.LastError != "" {
		t.Fatalf("expected RSS LastFetchedAt updated without error, got %+v err=%v", updatedFeed, err)
	}
}

// TestRefreshFeed_SingleBangumiAndExcludeCollection 测试单番源过滤掉合集并精确入库 12 集单集。
func TestRefreshFeed_SingleBangumiAndExcludeCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newRefreshTestDB(t)

	rssURL := "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370"
	feed := &model.RSSFeed{
		Name:          "败犬女主太多了！",
		URL:           rssURL,
		Enabled:       true,
		ExcludeFilter: "合集",
	}
	if err := db.RSS.Create(ctx, feed); err != nil {
		t.Fatalf("创建 RSS 失败: %v", err)
	}

	p := parser.New(nil, &conf.RssParserConfig{
		Filter: []string{"合集"},
	})
	r := New(db, p, rss.NewClient(network.Default()))
	enqueuer := &stubEnqueuer{db: db}
	r.RefreshFeed(ctx, feed, enqueuer)

	if len(enqueuer.enqueued) != 12 {
		t.Fatalf("期望入队 12 个种子，实际 %d 个", len(enqueuer.enqueued))
	}

	torrents, err := db.Torrent.List(ctx)
	if err != nil {
		t.Fatalf("查询种子列表失败: %v", err)
	}
	if len(torrents) != 12 {
		t.Fatalf("期望入库 12 个种子，实际 %d 个", len(torrents))
	}
	for _, tr := range torrents {
		if strings.Contains(tr.Name, "合集") {
			t.Errorf("合集种子不应入库: %s", tr.Name)
		}
		if tr.Episode <= 0 || tr.AnimeID == nil || tr.SubscriptionID == nil {
			t.Errorf("种子缺少标准集数或关联外键: %+v", tr)
		}
	}

	// 再次刷新同一源应全部命中已知 link 跳过，不再重复入队
	r.RefreshFeed(ctx, feed, enqueuer)
	if len(enqueuer.enqueued) != 12 {
		t.Fatalf("重复刷新不应再次入队，当前总数 %d", len(enqueuer.enqueued))
	}
}

// TestRefreshFeed_FilterDirection 验证 RSS 的 IncludeFilter / ExcludeFilter 方向正确。
func TestRefreshFeed_FilterDirection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rssURL := "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370"

	t.Run("ExcludeFilter 未命中时不应拦截番剧创建", func(t *testing.T) {
		t.Parallel()
		db := newRefreshTestDB(t)
		r := New(db, nil, rss.NewClient(network.Default()))
		r.RefreshFeed(ctx, &model.RSSFeed{
			Name:          "败犬女主太多了！",
			URL:           rssURL,
			ExcludeFilter: "不存在的排除关键字",
			Enabled:       true,
		}, &stubEnqueuer{db: db})

		animes, err := db.Anime.List(ctx)
		if err != nil || len(animes) == 0 {
			t.Fatalf("ExcludeFilter 未命中，但未创建番剧 (len=%d, err=%v)", len(animes), err)
		}
	})

	t.Run("IncludeFilter 未命中时应拦截番剧创建", func(t *testing.T) {
		t.Parallel()
		db := newRefreshTestDB(t)
		r := New(db, nil, rss.NewClient(network.Default()))
		r.RefreshFeed(ctx, &model.RSSFeed{
			Name:          "败犬女主太多了！",
			URL:           rssURL,
			IncludeFilter: "不存在的包含关键字",
			Enabled:       true,
		}, &stubEnqueuer{db: db})

		animes, err := db.Anime.List(ctx)
		if err != nil || len(animes) != 0 {
			t.Fatalf("IncludeFilter 未命中任何种子，但仍创建了 %d 个番剧 (err=%v)", len(animes), err)
		}
	})
}

// TestRefreshFeed_DisabledAnimeNeverResurrectsAndMultiSubgroupCoexists 验证两大核心回归场景：
//  1. 同一部番在聚合 RSS 中出现多个字幕组时，不锁字幕组，自动在同一 Anime 下派生两条独立 Subscription 并全部入队；
//  2. 用户禁用整部 Anime 后，后续新集或新字幕组再次刷新时通过 title_mappings 识别并直接跳过，0 外部请求、绝不复活重建。
func TestRefreshFeed_DisabledAnimeNeverResurrectsAndMultiSubgroupCoexists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newRefreshTestDB(t)

	const feedURL = "https://example.com/rss/multi"
	var round atomic.Int32
	round.Store(1)

	xmlRound1 := []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Multi Group Feed</title>
    <item>
      <title>[ANi] 测试新番语 - 01 [1080P]</title>
      <enclosure type="application/x-bittorrent" url="https://example.com/t/ani_01.torrent" />
    </item>
    <item>
      <title>[LoliHouse] 测试新番语 - 01 [WebRip 1080p]</title>
      <enclosure type="application/x-bittorrent" url="https://example.com/t/loli_01.torrent" />
    </item>
  </channel>
</rss>`)

	xmlRound2 := []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Multi Group Feed</title>
    <item>
      <title>[ANi] 测试新番语 - 02 [1080P]</title>
      <enclosure type="application/x-bittorrent" url="https://example.com/t/ani_02.torrent" />
    </item>
    <item>
      <title>[Sakurato] 测试新番语 - 02 [1080P]</title>
      <enclosure type="application/x-bittorrent" url="https://example.com/t/sakura_02.torrent" />
    </item>
  </channel>
</rss>`)

	var externalAPICalls atomic.Int32
	netClient, err := network.New(
		network.WithTransport(network.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() == feedURL {
				body := xmlRound1
				if round.Load() == 2 {
					body = xmlRound2
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(body)),
				}, nil
			}
			externalAPICalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		})),
		network.WithPerHostLimit(0, 0, 0),
		network.WithRetry(0, 0, 0),
		network.WithNoCache(),
	)
	if err != nil {
		t.Fatalf("network.New: %v", err)
	}
	t.Cleanup(netClient.Close)

	feed := &model.RSSFeed{Name: "聚合测试", URL: feedURL, Enabled: true}
	if err := db.RSS.Create(ctx, feed); err != nil {
		t.Fatalf("create rss: %v", err)
	}

	p := parser.New(netClient, nil)
	r := New(db, p, rss.NewClient(netClient))
	enq := &stubEnqueuer{db: db}

	// 第 1 轮：ANi 与 LoliHouse 同时发第 1 集 -> 只建 1 个 Anime，自动挂 2 条 Subscription，2 颗种子均入队
	r.RefreshFeed(ctx, feed, enq)

	animes, err := db.Anime.List(ctx)
	if err != nil || len(animes) != 1 {
		t.Fatalf("expected 1 anime, got %d (err=%v)", len(animes), err)
	}
	if len(animes[0].Subscriptions) != 2 {
		t.Fatalf("expected 2 subgroup subscriptions (ANi + LoliHouse), got %+v", animes[0].Subscriptions)
	}
	if len(enq.enqueued) != 2 {
		t.Fatalf("expected 2 torrents enqueued in round 1, got %d", len(enq.enqueued))
	}

	// 用户将该番禁用（拉黑整部番）
	if err := db.Anime.SetEnabled(ctx, false, animes[0].ID); err != nil {
		t.Fatalf("disable anime: %v", err)
	}

	// 第 2 轮：ANi 发第 2 集 + 新字幕组 Sakurato 发第 2 集 -> 必须直接跳过，0 次外网请求、0 新番复活、0 新入队
	callsBeforeRound2 := externalAPICalls.Load()
	round.Store(2)
	r.RefreshFeed(ctx, feed, enq)

	animesAfter, _ := db.Anime.List(ctx)
	if len(animesAfter) != 1 || animesAfter[0].Enabled {
		t.Fatalf("disabled anime resurrected or duplicated: %+v", animesAfter)
	}
	if len(animesAfter[0].Subscriptions) != 2 {
		t.Fatalf("disabled anime should not spawn Sakurato subscription, got %+v", animesAfter[0].Subscriptions)
	}
	if len(enq.enqueued) != 2 {
		t.Fatalf("disabled anime should not enqueue round 2 torrents, total=%d", len(enq.enqueued))
	}
	if gotCalls := externalAPICalls.Load() - callsBeforeRound2; gotCalls != 0 {
		t.Fatalf("disabled anime triggered %d external metadata API calls in round 2, want 0", gotCalls)
	}
}

// TestEnrichTitleMeta_AniBTPriority 验证 AniBT 结构化字段优先覆盖本地解析结果，缺失项回退本地解析值。
func TestEnrichTitleMeta_AniBTPriority(t *testing.T) {
	t.Parallel()

	raw := parser.ParseTitle("[黒ネズミたち] The Anime「幻想水滸傳」 / Gensou Suikoden - 09 (ABEMA 1920x1080 AVC AAC MKV)")
	got := parser.EnrichAniBT(raw, &rss.AniBTItem{
		AnimeTitle: "幻想水浒传",
		GroupName:  "Kirara Fantasia",
		Resolution: "1080p",
		Episode:    "10",
		Version:    "v2",
	})

	if got.Title != "幻想水浒传" {
		t.Errorf("Title = %q, want 幻想水浒传", got.Title)
	}
	if got.Group != "Kirara Fantasia" {
		t.Errorf("Group = %q, want Kirara Fantasia", got.Group)
	}
	if got.Resolution != "1080p" {
		t.Errorf("Resolution = %q, want 1080p", got.Resolution)
	}
	if got.Episode != 10 {
		t.Errorf("Episode = %d, want 10", got.Episode)
	}
	if got.Version != 2 {
		t.Errorf("Version = %d, want 2", got.Version)
	}

	// AniBT 字段为空或无效时保留本地解析值
	fallback := parser.EnrichAniBT(raw, &rss.AniBTItem{
		Episode: "0",
		Version: "invalid",
	})
	if fallback.Title != raw.Title || fallback.Group != raw.Group || fallback.Episode != raw.Episode {
		t.Errorf("fallback meta = %+v, want preserve raw %+v", fallback, raw)
	}
}
