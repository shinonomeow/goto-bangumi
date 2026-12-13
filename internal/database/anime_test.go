package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

func newMemoryTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := ":memory:"
	db, err := NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB failed: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNewDB_ForeignKeysEnabled(t *testing.T) {
	db := newMemoryTestDB(t)

	var fk int
	if err := db.gorm.Raw("PRAGMA foreign_keys;").Scan(&fk).Error; err != nil {
		t.Fatalf("query PRAGMA foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", fk)
	}
}

func TestAnime_CrossSourceMergeMultiSeasonAndSplitCour(t *testing.T) {
	db := newMemoryTestDB(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	// 1. 第 1 周：新番开播 Mikan 尚未收录，仅凭 TMDB (261343, S1) 建档
	week1 := &model.Anime{
		Sources: []model.AnimeSource{
			{
				Provider:     model.ProviderTMDB,
				ExternalID:   "261343",
				Season:       1,
				Title:        "千岁同学在弹珠汽水瓶里",
				Year:         "2025",
				EpisodeCount: 13,
				AirDate:      "2025-10-07",
				PosterURL:    "https://image.tmdb.org/t/p/w780/tmdb.jpg",
				SyncedAt:     now,
			},
		},
		TitleMappings: []model.TitleMapping{
			{NormTitle: "chitose-kun", RawTitle: "Chitose-kun", Season: 1, Subgroup: "ANi"},
		},
	}
	created, err := db.Anime.CreateOrMerge(ctx, week1)
	if err != nil {
		t.Fatalf("week1 CreateOrMerge failed: %v", err)
	}
	if created.ID == 0 || created.Title != "千岁同学在弹珠汽水瓶里" || created.TotalEpisodes != 13 {
		t.Fatalf("unexpected week1 anime: %+v", created)
	}
	// TotalEpisodes = 13 应自动预置 13 集未下载记录
	eps, err := db.Episode.ListByAnimeID(ctx, created.ID)
	if err != nil || len(eps) != 13 {
		t.Fatalf("expected 13 pre-populated episodes, got %d (err=%v)", len(eps), err)
	}

	// 用户手动修改了自定义标题
	created.CustomTitle = "我自定义的千岁标题"
	if err := db.Anime.Update(ctx, created); err != nil {
		t.Fatalf("update custom_title failed: %v", err)
	}

	// 2. 第 2 周：Mikan 收录了该番 (mikan=3774)，同时带有相同的 TMDB (261343, S1) -> 应自动合并到同一 Anime，
	// 升级客观 Title 与 PosterURL 为 Mikan 数据，但保留用户的 CustomTitle 不被冲掉
	week2 := &model.Anime{
		Sources: []model.AnimeSource{
			{
				Provider:   model.ProviderMikan,
				ExternalID: "3774",
				Season:     1,
				Title:      "弹珠汽水瓶里的千岁同学",
				PosterURL:  "https://mikanani.me/images/Bangumi/202510/3774.jpg",
				SyncedAt:   now.Add(time.Hour),
			},
			{
				Provider:     model.ProviderTMDB,
				ExternalID:   "261343",
				Season:       1,
				Title:        "千岁同学在弹珠汽水瓶里",
				Year:         "2025",
				EpisodeCount: 13,
				PosterURL:    "https://image.tmdb.org/t/p/w780/tmdb.jpg",
				SyncedAt:     now.Add(time.Hour),
			},
		},
		TitleMappings: []model.TitleMapping{
			{NormTitle: "弹珠汽水瓶里的千岁同学", RawTitle: "弹珠汽水瓶里的千岁同学", Season: 1, Subgroup: "Sakurato"},
		},
	}
	merged, err := db.Anime.CreateOrMerge(ctx, week2)
	if err != nil {
		t.Fatalf("week2 CreateOrMerge failed: %v", err)
	}
	if merged.ID != created.ID {
		t.Fatalf("expected week2 to merge into anime %d, got new ID %d", created.ID, merged.ID)
	}
	if merged.Title != "弹珠汽水瓶里的千岁同学" || merged.PosterURL != "https://mikanani.me/images/Bangumi/202510/3774.jpg" {
		t.Fatalf("expected Mikan title & poster upgraded, got title=%q poster=%q", merged.Title, merged.PosterURL)
	}
	if merged.CustomTitle != "我自定义的千岁标题" || merged.EffectiveTitle() != "我自定义的千岁标题" {
		t.Fatalf("custom_title was overwritten: %+v", merged)
	}
	if len(merged.Sources) != 2 {
		t.Fatalf("expected 2 merged sources (tmdb+mikan), got %d", len(merged.Sources))
	}

	// 3. 同 TMDB ID (261343) 的第 2 季 (Season=2) -> 必须独立成新 Anime，绝不吞并进第 1 季
	season2 := &model.Anime{
		Sources: []model.AnimeSource{
			{
				Provider:     model.ProviderTMDB,
				ExternalID:   "261343",
				Season:       2,
				Title:        "弹珠汽水瓶里的千岁同学",
				Year:         "2026",
				EpisodeCount: 12,
				SyncedAt:     now,
			},
		},
		TitleMappings: []model.TitleMapping{
			{NormTitle: "弹珠汽水瓶里的千岁同学", RawTitle: "弹珠汽水瓶里的千岁同学", Season: 2, Subgroup: "Sakurato"},
		},
	}
	s2Anime, err := db.Anime.CreateOrMerge(ctx, season2)
	if err != nil {
		t.Fatalf("season2 CreateOrMerge failed: %v", err)
	}
	if s2Anime.ID == created.ID || s2Anime.Season != 2 {
		t.Fatalf("season 2 collided with season 1: s1=%d s2=%+v", created.ID, s2Anime)
	}

	// 验证 title_mappings 按季严格隔离：同标题同字幕组，S1 命中 created.ID，S2 命中 s2Anime.ID
	gotS1, err := db.Anime.ResolveByTitleMapping(ctx, "弹珠汽水瓶里的千岁同学", 1, "Sakurato")
	if err != nil || gotS1.ID != created.ID {
		t.Fatalf("ResolveByTitleMapping S1 = (%+v, %v), want ID %d", gotS1, err, created.ID)
	}
	gotS2, err := db.Anime.ResolveByTitleMapping(ctx, "弹珠汽水瓶里的千岁同学", 2, "Sakurato")
	if err != nil || gotS2.ID != s2Anime.ID {
		t.Fatalf("ResolveByTitleMapping S2 = (%+v, %v), want ID %d", gotS2, err, s2Anime.ID)
	}
	// 新字幕组 LoliHouse 首次出现同 (norm_title, season=2) 时，应能直接跨组复用 s2Anime.ID
	gotCrossGroup, err := db.Anime.ResolveByTitleMapping(ctx, "弹珠汽水瓶里的千岁同学", 2, "LoliHouse")
	if err != nil || gotCrossGroup.ID != s2Anime.ID {
		t.Fatalf("cross-subgroup ResolveByTitleMapping S2 = (%+v, %v), want ID %d", gotCrossGroup, err, s2Anime.ID)
	}

	// 4. 分割放送下半季：TMDB 仍算 (261343, Season 1)，但 Mikan 是全新词条 ID (mikan=4100 != 3774)
	// 按“Mikan / BgmTV 优先”策略，不应合并进 Part 1，且两个 Anime 都能合法保存各自的 TMDB 快照
	splitCourPart2 := &model.Anime{
		Sources: []model.AnimeSource{
			{
				Provider:   model.ProviderMikan,
				ExternalID: "4100",
				Season:     1,
				Title:      "弹珠汽水瓶里的千岁同学 Part 2",
				SyncedAt:   now,
			},
			{
				Provider:   model.ProviderTMDB,
				ExternalID: "261343",
				Season:     1,
				Title:      "千岁同学在弹珠汽水瓶里",
				Year:       "2026",
				SyncedAt:   now,
			},
		},
	}
	part2Anime, err := db.Anime.CreateOrMerge(ctx, splitCourPart2)
	if err != nil {
		t.Fatalf("split-cour Part 2 CreateOrMerge failed: %v", err)
	}
	if part2Anime.ID == created.ID {
		t.Fatalf("split-cour Part 2 (mikan=4100) should NOT merge into Part 1 (mikan=3774, id=%d)", created.ID)
	}
}

func TestMultiSubgroupSubscriptionsOffsetSyncAndCascadeDelete(t *testing.T) {
	db := newMemoryTestDB(t)
	ctx := context.Background()

	rss := &model.RSSFeed{
		Name:    "我的番组",
		URL:     "https://mikanani.me/RSS/MyBangumi?token=abc",
		Source:  "mikan",
		Scope:   "multi",
		Enabled: true,
	}
	if err := db.RSS.Create(ctx, rss); err != nil {
		t.Fatalf("create rss: %v", err)
	}

	anime, err := db.Anime.CreateOrMerge(ctx, &model.Anime{
		Title:         "败犬女主太多了",
		Year:          "2024",
		Season:        2,
		TotalEpisodes: 12,
	})
	if err != nil {
		t.Fatalf("create anime: %v", err)
	}

	// 同一番剧下不锁字幕组，同时挂载 ANi 与 LoliHouse 两条规则，各自独立 Offset
	subANi, createdA, err := db.Subscription.GetOrCreate(ctx, &model.Subscription{
		AnimeID:  anime.ID,
		RSSID:    model.UintPtr(rss.ID),
		Subgroup: "ANi",
		Offset:   -12,
		Enabled:  true,
	})
	if err != nil || !createdA {
		t.Fatalf("GetOrCreate ANi = (%v, %v), want created=true", createdA, err)
	}
	subLoli, createdB, err := db.Subscription.GetOrCreate(ctx, &model.Subscription{
		AnimeID:  anime.ID,
		RSSID:    model.UintPtr(rss.ID),
		Subgroup: "LoliHouse",
		Offset:   0,
		Enabled:  true,
	})
	if err != nil || !createdB || subLoli.ID == subANi.ID {
		t.Fatalf("GetOrCreate LoliHouse = (%+v, %v, %v), want independent subscription", subLoli, createdB, err)
	}

	// 关联一颗 ANi 第 14 集种子（初始 offset=-12 -> episode=2）
	tr := &model.Torrent{
		Link:           "https://mikanani.me/Download/ep14.torrent",
		AnimeID:        model.UintPtr(anime.ID),
		SubscriptionID: model.UintPtr(subANi.ID),
		RSSID:          model.UintPtr(rss.ID),
		Name:           "[ANi] 败犬女主太多了 - 14",
		Subgroup:       "ANi",
		RawEpisode:     14,
		Episode:        2,
	}
	if err := db.Torrent.Create(ctx, tr); err != nil {
		t.Fatalf("create torrent: %v", err)
	}

	// 修改 subANi.Offset 为 -13，关联种子的标准集数应自动同步重算为 1
	subANi.Offset = -13
	if err := db.Subscription.Update(ctx, subANi); err != nil {
		t.Fatalf("update subscription offset: %v", err)
	}
	reloadedTr, err := db.Torrent.GetByURL(ctx, tr.Link)
	if err != nil || reloadedTr.Episode != 1 {
		t.Fatalf("expected torrent episode recalculated to 1, got %+v (err=%v)", reloadedTr, err)
	}

	// 标记单集落盘并检查批量计数
	if err := db.Episode.MarkDownloaded(ctx, model.Episode{
		AnimeID:   anime.ID,
		Number:    1,
		Version:   1,
		TorrentID: model.UintPtr(reloadedTr.ID),
		FilePath:  "败犬女主太多了 (2024)/Season 2/败犬女主太多了 S02E01.mp4",
	}); err != nil {
		t.Fatalf("MarkDownloaded: %v", err)
	}
	counts, err := db.Episode.CountDownloadedByAnimeIDs(ctx, []uint{anime.ID})
	if err != nil || counts[anime.ID] != 1 {
		t.Fatalf("CountDownloadedByAnimeIDs = (%v, %v), want 1", counts, err)
	}

	// 禁用番剧季：记录不消失，Resolve / List 仍能找到且 Enabled == false（杜绝软删除复活 Bug）
	if err := db.Anime.SetEnabled(ctx, false, anime.ID); err != nil {
		t.Fatalf("disable anime: %v", err)
	}
	disabledAnime, err := db.Anime.GetByID(ctx, anime.ID)
	if err != nil || disabledAnime.Enabled {
		t.Fatalf("expected disabled anime visible with Enabled=false, got %+v err=%v", disabledAnime, err)
	}

	// 删除 RSS 源：外键 ON DELETE SET NULL 应自动将 subscription.rss_id 与 torrent.rss_id 置为 nil，不断裂报错
	if err := db.RSS.Delete(ctx, rss.ID); err != nil {
		t.Fatalf("delete rss: %v", err)
	}
	subAfterRSSDel, err := db.Subscription.GetByID(ctx, subANi.ID)
	if err != nil || subAfterRSSDel.RSSID != nil {
		t.Fatalf("expected subscription.RSSID set to nil after RSS delete, got %+v err=%v", subAfterRSSDel, err)
	}

	// 彻底物理删除 Anime：外键 ON DELETE CASCADE 应自动清空关联 subscriptions / episodes，并将 torrent.anime_id 置为 nil
	if err := db.Anime.Delete(ctx, anime.ID); err != nil {
		t.Fatalf("delete anime: %v", err)
	}
	subsLeft, _ := db.Subscription.ListByAnimeID(ctx, anime.ID)
	epsLeft, _ := db.Episode.ListByAnimeID(ctx, anime.ID)
	if len(subsLeft) != 0 || len(epsLeft) != 0 {
		t.Fatalf("expected cascade delete of subscriptions(%d) and episodes(%d)", len(subsLeft), len(epsLeft))
	}
	trAfterAnimeDel, err := db.Torrent.GetByURL(ctx, tr.Link)
	if err != nil || trAfterAnimeDel.AnimeID != nil || trAfterAnimeDel.SubscriptionID != nil {
		t.Fatalf("expected torrent FKs set to nil after Anime delete, got %+v err=%v", trAfterAnimeDel, err)
	}
}

func TestTransactionAndErrNotFound(t *testing.T) {
	db := newMemoryTestDB(t)
	ctx := context.Background()

	// 未查到记录时应匹配 ErrNotFound
	if _, err := db.RSS.GetByID(ctx, 999); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// 事务返回错误时应整体回滚
	rollbackErr := errors.New("force rollback")
	err := db.Transaction(ctx, func(tx *DB) error {
		if err := tx.RSS.Create(ctx, &model.RSSFeed{Name: "tx-rss", URL: "https://example.com/tx-rss", Enabled: true}); err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	if _, err := db.RSS.GetByURL(ctx, "https://example.com/tx-rss"); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("expected rolled-back RSS not found, got %v", err)
	}

	// 事务正常返回 nil 时应提交成功
	if err := db.Transaction(ctx, func(tx *DB) error {
		if err := tx.RSS.Create(ctx, &model.RSSFeed{Name: "ok-rss", URL: "https://example.com/ok-rss", Enabled: true}); err != nil {
			return err
		}
		return tx.Torrent.Create(ctx, &model.Torrent{Link: "https://example.com/ok.torrent", Name: "ok"})
	}); err != nil {
		t.Fatalf("Transaction commit failed: %v", err)
	}
	if _, err := db.RSS.GetByURL(ctx, "https://example.com/ok-rss"); err != nil {
		t.Fatalf("expected committed RSS, got %v", err)
	}
	if _, err := db.Torrent.GetByURL(ctx, "https://example.com/ok.torrent"); err != nil {
		t.Fatalf("expected committed Torrent, got %v", err)
	}
}
