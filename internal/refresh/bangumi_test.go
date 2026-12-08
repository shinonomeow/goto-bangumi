package refresh

import (
	"context"
	"strings"
	"testing"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

type stubEnqueuer struct {
	db      *database.DB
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

// TestFindNewBangumi_NormalFlow 测试 FindNewBangumi 的正常流程
func TestFindNewBangumi_NormalFlow(t *testing.T) {
	t.Parallel()
	// 创建内存数据库
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rssURL := "https://mikanani.me/RSS/MyBangumi?token=test"
	rssItem := &model.RSSItem{
		Name: "我的番组",
		Link: rssURL,
	}
	r := New(db, nil, rss.NewClient(network.Default()))
	r.FindNewBangumi(context.Background(), rssItem)

	// 等待 goroutine 完成
	time.Sleep(1 * time.Second)

	// 验证创建的番剧
	finalBangumis, err := db.Bangumi.List()
	if err != nil {
		t.Fatalf("查询番剧列表失败: %v", err)
	}

	t.Logf("创建了 %d 个番剧", len(finalBangumis))

	// 验证创建了预期的番剧
	expectedBangumis := map[string]struct {
		year   string
		season int
	}{
		"弹珠汽水瓶里的千岁同学": {year: "2025", season: 1},
		"跨越种族与你相恋":    {year: "2025", season: 1},
		"桃源暗鬼":        {year: "2025", season: 1},
		"异世界四重奏":      {year: "2019", season: 3},
	}

	for _, bangumi := range finalBangumis {
		t.Logf("番剧: %s, Year: %s, Season: %d, MikanID: %v, TmdbID: %v",
			bangumi.OfficialTitle, bangumi.Year, bangumi.Season, bangumi.MikanID, bangumi.TmdbID)

		expected, ok := expectedBangumis[bangumi.OfficialTitle]
		if !ok {
			t.Logf("意外的番剧: %s", bangumi.OfficialTitle)
			continue
		}

		if bangumi.Year != expected.year {
			t.Errorf("番剧 '%s' 的 Year = %v, 期望 %v", bangumi.OfficialTitle, bangumi.Year, expected.year)
		}
		if bangumi.Season != expected.season {
			t.Errorf("番剧 '%s' 的 Season = %v, 期望 %v", bangumi.OfficialTitle, bangumi.Season, expected.season)
		}
	}

	// 验证创建了 4 个番剧
	if len(finalBangumis) < 4 {
		t.Errorf("期望至少创建 4 个番剧，但只创建了 %d 个", len(finalBangumis))
	}
}

// TestGetTorrents 测试 getTorrents 函数
func TestGetTorrents(t *testing.T) {
	t.Parallel()
	// 初始化内存数据库
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rssURL := "https://mikanani.me/RSS/MyBangumi?token=test"
	r := New(db, nil, rss.NewClient(network.Default()))
	torrents := r.getTorrents(context.Background(), rssURL)

	// 验证返回的种子数量
	if len(torrents) == 0 {
		t.Fatal("期望获取到种子，但返回了空列表")
	}

	t.Logf("获取到 %d 个种子", len(torrents))

	// 验证种子基本信息
	for i, torrent := range torrents {
		if torrent.Name == "" {
			t.Errorf("第 %d 个种子名称为空", i)
		}
		if torrent.Link == "" {
			t.Errorf("第 %d 个种子 Link 为空", i)
		}
		t.Logf("种子 %d: %s", i+1, torrent.Name)
	}
}

// TestGetTorrents_WithExisting 测试 getTorrents 过滤已存在种子
func TestGetTorrents_WithExisting(t *testing.T) {
	t.Parallel()
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rssURL := "https://mikanani.me/RSS/MyBangumi?token=test"

	ctx := context.Background()

	r := New(db, nil, rss.NewClient(network.Default()))
	// 第一次获取
	firstTorrents := r.getTorrents(ctx, rssURL)
	if len(firstTorrents) == 0 {
		t.Fatal("第一次获取种子失败")
	}

	// 将第一个种子标记为下载中
	firstTorrents[0].Status = model.TorrentDownloading
	db.Torrent.Create(ctx, firstTorrents[0])

	// 第二次获取，应该少一个
	secondTorrents := r.getTorrents(ctx, rssURL)
	if len(secondTorrents) != len(firstTorrents)-1 {
		t.Errorf("期望 %d 个种子，实际 %d 个", len(firstTorrents)-1, len(secondTorrents))
	}
}

// TestRefreshRSS 测试 RefreshRSS 的完整流程
// RSS 源: https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370
// 番剧: 败犬女主太多了！ (13 条种子: 1 条合集 + 12 集单集)
// 排除: 合集
func TestRefreshRSS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. 初始化内存数据库
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 2. 创建 RSS 订阅
	rssURL := "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370"
	rssItem := &model.RSSItem{
		Name:          "败犬女主太多了！",
		Link:          rssURL,
		Enabled:       true,
		ExcludeFilter: "合集",
	}
	if err := db.RSS.Create(ctx, rssItem); err != nil {
		t.Fatalf("创建 RSS 失败: %v", err)
	}

	// 注入带 exclude filter 的独立 Parser，避免修改全局状态
	p := parser.New(nil, &conf.RssParserConfig{
		Filter: []string{"合集"},
	})
	r := New(db, p, rss.NewClient(network.Default()))

	// 3. 调用 FindNewBangumi 发现新番并创建 Bangumi + EpisodeMetadata
	r.FindNewBangumi(ctx, rssItem)

	// 验证 bangumi 已创建
	bangumis, err := db.Bangumi.List()
	if err != nil {
		t.Fatalf("查询番剧列表失败: %v", err)
	}
	if len(bangumis) == 0 {
		t.Fatal("FindNewBangumi 未创建任何番剧")
	}
	t.Logf("FindNewBangumi 创建了 %d 个番剧", len(bangumis))
	for _, b := range bangumis {
		t.Logf("  番剧: %s, Year: %s, Season: %d, ExcludeFilter: %q", b.OfficialTitle, b.Year, b.Season, b.ExcludeFilter)
	}

	// 4. 调用 RefreshRSS 将过滤后的新种子统一入队
	enqueuer := &stubEnqueuer{db: db}
	r.RefreshRSS(ctx, rssURL, enqueuer)

	// 5. 验证结果
	if len(enqueuer.enqueued) != 12 {
		t.Errorf("期望入队 12 个种子，实际 %d 个", len(enqueuer.enqueued))
	}

	// 检查入库的种子数量（应该是 12，排除了 1 条合集）
	torrents, err := db.Torrent.List(ctx)
	if err != nil {
		t.Fatalf("查询种子列表失败: %v", err)
	}

	t.Logf("入库种子数量: %d", len(torrents))
	for _, torrent := range torrents {
		t.Logf("  种子: %s", torrent.Name)
		// 验证没有合集被入库
		if strings.Contains(torrent.Name, "合集") {
			t.Errorf("合集种子不应该被入库: %s", torrent.Name)
		}
	}

	// RSS 共 13 条，排除 1 条合集，应该入库 12 条
	if len(torrents) != 12 {
		t.Errorf("期望入库 12 个种子，实际 %d 个", len(torrents))
	}
}

// TestFindNewBangumi_FilterDirection 验证 RSS 的 IncludeFilter / ExcludeFilter 参数顺序正确
func TestFindNewBangumi_FilterDirection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rssURL := "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370"

	t.Run("ExcludeFilter 未命中时不应拦截番剧创建", func(t *testing.T) {
		t.Parallel()
		memoryDB := ":memory:"
		db, err := database.NewDB(&memoryDB)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		r := New(db, nil, rss.NewClient(network.Default()))
		r.FindNewBangumi(ctx, &model.RSSItem{
			Name:          "败犬女主太多了！",
			Link:          rssURL,
			ExcludeFilter: "不存在的排除关键字",
		})

		bangumis, err := db.Bangumi.List()
		if err != nil {
			t.Fatalf("查询番剧列表失败: %v", err)
		}
		if len(bangumis) == 0 {
			t.Fatal("ExcludeFilter 未命中任何种子，但 FindNewBangumi 未创建番剧（可能 include/exclude 传反）")
		}
	})

	t.Run("IncludeFilter 未命中时应拦截番剧创建", func(t *testing.T) {
		t.Parallel()
		memoryDB := ":memory:"
		db, err := database.NewDB(&memoryDB)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		r := New(db, nil, rss.NewClient(network.Default()))
		r.FindNewBangumi(ctx, &model.RSSItem{
			Name:          "败犬女主太多了！",
			Link:          rssURL,
			IncludeFilter: "不存在的包含关键字",
		})

		bangumis, err := db.Bangumi.List()
		if err != nil {
			t.Fatalf("查询番剧列表失败: %v", err)
		}
		if len(bangumis) != 0 {
			t.Fatalf("IncludeFilter 未命中任何种子，但仍创建了 %d 个番剧", len(bangumis))
		}
	})
}

func TestCreateBangumi(t *testing.T) {
	// 创建内存数据库，测试完成后自动释放
	memoryDB := ":memory:"
	db, err := database.NewDB(&memoryDB)
	if err != nil {
		t.Fatalf("创建测试数据库失败: %v", err)
	}
	defer db.Close()

	torrent := &model.Torrent{
		Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:EXAMPLE1",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	}
	rssLink := "https://mikanani.me/RSS/Search?searchstr=ANI"
	rssItem := &model.RSSItem{
		Name: "ANI",
		Link: rssLink,
	}

	// 调用被测函数
	r := &Refresher{db: db}
	r.createBangumi(context.Background(), torrent, rssItem)

	// 验证数据库中是否创建了番剧
	bangumi, err := db.Bangumi.GetByOfficialTitle("弹珠汽水瓶里的千岁同学")
	if err != nil {
		t.Fatalf("查询番剧失败: %v", err)
	}
	if bangumi == nil {
		t.Fatal("未找到期望的番剧: 弹珠汽水瓶里的千岁同学")
	}

	// 验证基础信息
	if bangumi.OfficialTitle != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("OfficialTitle = %v, want 弹珠汽水瓶里的千岁同学", bangumi.OfficialTitle)
	}
	if bangumi.Year != "2025" {
		t.Errorf("Year = %v, want 2025", bangumi.Year)
	}
	if bangumi.Season != 1 {
		t.Errorf("Season = %v, want 1", bangumi.Season)
	}
	if bangumi.RSSLink != rssLink {
		t.Errorf("RSSLink = %v, want %v", bangumi.RSSLink, rssLink)
	}

	// 验证 MikanItem
	if bangumi.MikanID == nil || *bangumi.MikanID != 3774 {
		t.Errorf("MikanID = %v, want 3774", bangumi.MikanID)
	}

	// 验证 TmdbItem
	if bangumi.TmdbID == nil || *bangumi.TmdbID != 261343 {
		t.Errorf("TmdbID = %v, want 261343", bangumi.TmdbID)
	}
}
