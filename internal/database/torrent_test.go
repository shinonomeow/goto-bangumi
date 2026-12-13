package database

import (
	"context"
	"testing"
	"time"

	"goto-bangumi/internal/model"
)

// TestAddTorrent 测试 Torrent 相关数据库操作，每个子测试验证一个函数的功能
func TestAddTorrent(t *testing.T) {
	testdb := ":memory:"
	db, err := NewDB(&testdb)
	if err != nil {
		t.Fatalf("Failed to create database: %v", err)
	}
	defer db.Close()

	// 测试数据来源于 mikanani.me 真实种子数据
	torrents := []model.Torrent{
		{
			Link:        "https://mikanani.me/Download/20250829/1b13cab156276b2d29db032e12ee5548afb3f847.torrent",
			Name:        "[ANi]  卡片战斗!! 先导者 Divinez 第四季「DELUXE 决胜篇」 - 07 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			Status:      model.TorrentPending,
			DownloadUID: "1b13cab156276b2d29db032e12ee5548afb3f847",
			Homepage:    "https://mikanani.me/Home/Episode/1b13cab156276b2d29db032e12ee5548afb3f847",
		},
		{
			Link:        "https://mikanani.me/Download/20250829/19f198e968610981f93699397657cf5126cc8cdd.torrent",
			Name:        "[ANi] The Water Magician /  水属性的魔法师 - 08 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			Status:      model.TorrentPending,
			DownloadUID: "",
			Homepage:    "https://mikanani.me/Home/Episode/19f198e968610981f93699397657cf5126cc8cdd",
		},
		{
			Link:        "https://mikanani.me/Download/20250829/a2c46c18f5ad6a7482dd124892017a662794e81f.torrent",
			Name:        "[ANi] Dan Da Dan S02 /  胆大党 第二季 - 21 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			Status:      model.TorrentCompleted,
			DownloadUID: "a2c46c18f5ad6a7482dd124892017a662794e81f",
			Homepage:    "https://mikanani.me/Home/Episode/a2c46c18f5ad6a7482dd124892017a662794e81f",
		},
		{
			Link:        "https://mikanani.me/Download/20250828/515e32e6165f4fbfb77d8c4a84bde62422e70661.torrent",
			Name:        "[ANi] Dr STONE S04 /  Dr.STONE 新石纪 第四季 - 20 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			Status:      model.TorrentCompleted,
			DownloadUID: "515e32e6165f4fbfb77d8c4a84bde62422e70661",
			Homepage:    "https://mikanani.me/Home/Episode/515e32e6165f4fbfb77d8c4a84bde62422e70661",
		},
		{
			Link:        "https://mikanani.me/Download/20250827/49c1f67d3c239ae061147b978999838483a65181.torrent",
			Name:        "[ANi] Tate no Yuusha no Nariagari /  盾之勇者成名录 Season 4 - 08 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			Status:      model.TorrentCompleted,
			DownloadUID: "49c1f67d3c239ae061147b978999838483a65181",
			Homepage:    "https://mikanani.me/Home/Episode/49c1f67d3c239ae061147b978999838483a65181",
		},
	}

	ctx := context.Background()
	const testDUID = "abc123def456"

	t.Run("BatchCreate", func(t *testing.T) {
		for i := range torrents {
			if err := db.Torrent.Create(ctx, &torrents[i]); err != nil {
				t.Fatalf("Failed to create torrent %d: %v", i, err)
			}
		}
		var count int64
		db.gorm.Model(&model.Torrent{}).Count(&count)
		if count != int64(len(torrents)) {
			t.Fatalf("Expected %d torrents in DB, got %d", len(torrents), count)
		}
	})

	t.Run("CreateDuplicate", func(t *testing.T) {
		dup := torrents[0]
		dup.Name = "This name should NOT overwrite"
		created, err := db.Torrent.CreateIfNotExists(ctx, &dup)
		if err != nil {
			t.Fatalf("Duplicate CreateIfNotExists should not error, got: %v", err)
		}
		if created {
			t.Fatal("Duplicate CreateIfNotExists should return created=false")
		}
	})

	t.Run("GetByURL", func(t *testing.T) {
		got, err := db.Torrent.GetByURL(ctx, torrents[0].Link)
		if err != nil {
			t.Fatalf("Torrent.GetByURL failed: %v", err)
		}
		if got.Name != torrents[0].Name || got.Status != model.TorrentPending {
			t.Fatalf("got = (%q, %s), want (%q, pending)", got.Name, got.Status, torrents[0].Name)
		}
	})

	t.Run("CASLifecycleTransitions", func(t *testing.T) {
		pushedAt := time.Now().Truncate(time.Second)

		// pending -> downloading
		ok, err := db.Torrent.MarkDownloading(ctx, torrents[1].Link, testDUID, pushedAt)
		if err != nil || !ok {
			t.Fatalf("MarkDownloading = (%v, %v), want (true, nil)", ok, err)
		}
		got, err := db.Torrent.GetByDownloadUID(ctx, testDUID)
		if err != nil || got.Status != model.TorrentDownloading || got.PushedAt == nil {
			t.Fatalf("after MarkDownloading got=%+v err=%v", got, err)
		}

		// CAS 拒绝非法前驱状态（已为 downloading 再调 MarkDownloading 应返回 false）
		if ok, err := db.Torrent.MarkDownloading(ctx, torrents[1].Link, "other", pushedAt); err != nil || ok {
			t.Fatalf("duplicate MarkDownloading = (%v, %v), want (false, nil)", ok, err)
		}

		// UpdateDownloadUID 修正 Hybrid 主 hash
		const canonical = "canonicalv2hash"
		if ok, err := db.Torrent.UpdateDownloadUID(ctx, torrents[1].Link, canonical); err != nil || !ok {
			t.Fatalf("UpdateDownloadUID = (%v, %v), want (true, nil)", ok, err)
		}

		// downloading -> downloaded
		if ok, err := db.Torrent.MarkDownloaded(ctx, torrents[1].Link); err != nil || !ok {
			t.Fatalf("MarkDownloaded = (%v, %v), want (true, nil)", ok, err)
		}
		downloaded, err := db.Torrent.ListByStatusWithDetails(ctx, model.TorrentDownloaded, 0)
		if err != nil || len(downloaded) != 1 || downloaded[0].Link != torrents[1].Link {
			t.Fatalf("ListByStatusWithDetails(downloaded) = (%+v, %v)", downloaded, err)
		}
		byID, err := db.Torrent.GetByID(ctx, downloaded[0].ID)
		if err != nil || byID.Link != torrents[1].Link {
			t.Fatalf("GetByID(%d) = (%+v, %v)", downloaded[0].ID, byID, err)
		}

		// downloaded -> failed (stage=renaming) -> ResetStatus back to downloaded -> completed
		if ok, err := db.Torrent.MarkFailed(ctx, torrents[1].Link, model.TorrentDownloaded, model.StageRenaming, "parse err"); err != nil || !ok {
			t.Fatalf("MarkFailed = (%v, %v), want (true, nil)", ok, err)
		}
		got, _ = db.Torrent.GetByURL(ctx, torrents[1].Link)
		if got.Status != model.TorrentFailed || got.FailedStage != model.StageRenaming || got.ErrorMsg != "parse err" {
			t.Fatalf("after MarkFailed got=%+v", got)
		}

		if ok, err := db.Torrent.ResetStatus(ctx, torrents[1].Link, model.TorrentFailed, model.TorrentDownloaded, false); err != nil || !ok {
			t.Fatalf("ResetStatus = (%v, %v), want (true, nil)", ok, err)
		}
		got, _ = db.Torrent.GetByURL(ctx, torrents[1].Link)
		if got.Status != model.TorrentDownloaded || got.DownloadUID != canonical || got.ErrorMsg != "" {
			t.Fatalf("after ResetStatus got=%+v", got)
		}

		if ok, err := db.Torrent.MarkCompleted(ctx, torrents[1].Link, model.TorrentDownloaded); err != nil || !ok {
			t.Fatalf("MarkCompleted = (%v, %v), want (true, nil)", ok, err)
		}
		got, _ = db.Torrent.GetByURL(ctx, torrents[1].Link)
		if got.Status != model.TorrentCompleted || !got.IsDownloaded() || !got.IsRenamed() {
			t.Fatalf("after MarkCompleted got=%+v", got)
		}
	})

	t.Run("CountByStatus", func(t *testing.T) {
		counts, err := db.Torrent.CountByStatus(ctx)
		if err != nil {
			t.Fatalf("CountByStatus failed: %v", err)
		}
		if counts[model.TorrentPending] != 1 || counts[model.TorrentCompleted] != 4 {
			t.Fatalf("unexpected counts: %+v", counts)
		}
	})

	t.Run("CheckNew", func(t *testing.T) {
		candidates := []*model.Torrent{
			{Link: torrents[0].Link},
			{Link: "https://mikanani.me/Download/new/new1.torrent"},
			{Link: torrents[1].Link},
			{Link: "https://mikanani.me/Download/new/new2.torrent"},
		}
		newOnes, err := db.Torrent.CheckNew(ctx, candidates)
		if err != nil {
			t.Fatalf("Torrent.CheckNew failed: %v", err)
		}
		if len(newOnes) != 2 {
			t.Fatalf("Expected 2 new torrents, got %d", len(newOnes))
		}
	})

	t.Run("UpsertDisabled", func(t *testing.T) {
		// 1. 不存在的 link 应插入 disabled 占位记录
		placeholderLink := "https://mikanani.me/Download/new/disabled_placeholder.torrent"
		if err := db.Torrent.UpsertDisabled(ctx, &model.Torrent{
			Link: placeholderLink,
			Name: "placeholder ep",
		}); err != nil {
			t.Fatalf("UpsertDisabled placeholder failed: %v", err)
		}
		got, err := db.Torrent.GetByURL(ctx, placeholderLink)
		if err != nil || got.Status != model.TorrentDisabled || got.Name != "placeholder ep" {
			t.Fatalf("after UpsertDisabled placeholder got=%+v err=%v", got, err)
		}

		// 2. 已存在的 link 应切换为 disabled、清空失败信息且保留原有非空名称
		_, _ = db.Torrent.MarkFailed(ctx, torrents[0].Link, model.TorrentPending, model.StageAdding, "boom")
		if err := db.Torrent.UpsertDisabled(ctx, &model.Torrent{
			Link: torrents[0].Link,
			Name: "should not overwrite existing name",
		}); err != nil {
			t.Fatalf("UpsertDisabled existing failed: %v", err)
		}
		got, err = db.Torrent.GetByURL(ctx, torrents[0].Link)
		if err != nil || got.Status != model.TorrentDisabled || got.FailedStage != "" || got.ErrorMsg != "" || got.Name != torrents[0].Name {
			t.Fatalf("after UpsertDisabled existing got=%+v err=%v", got, err)
		}
		_ = db.Torrent.DeleteByURL(ctx, placeholderLink)
	})

	t.Run("DeleteMethods", func(t *testing.T) {
		if err := db.Torrent.Delete(ctx, torrents[4].Link); err != nil {
			t.Fatalf("Delete failed: %v", err)
		}
		if _, err := db.Torrent.GetByURL(ctx, torrents[4].Link); err == nil {
			t.Fatal("Expected error when getting deleted torrent")
		}
		if err := db.Torrent.DeleteByURL(ctx, torrents[3].Link); err != nil {
			t.Fatalf("DeleteByURL failed: %v", err)
		}
		if err := db.Torrent.DeleteByDownloadUID(ctx, torrents[2].DownloadUID); err != nil {
			t.Fatalf("DeleteByDownloadUID failed: %v", err)
		}
	})
}
