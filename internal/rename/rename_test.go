package rename

import (
	"context"
	"fmt"
	"testing"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
)

// setupMockClient 创建用于测试的 mock download client
func setupMockClient() *download.DownloadClient {
	mockDownloader := download.NewMockDownloader()
	mockConfig := &conf.DownloaderConfig{
		SavePath: "",
		Type:     "mock",
	}
	mockDownloader.Init(mockConfig)

	dlClient := download.NewDownloadClient()
	dlClient.Init(mockConfig)
	dlClient.Downloader = mockDownloader
	return dlClient
}

func TestRename_SingleFile(t *testing.T) {
	// 我推的孩子 Season 2, 单个文件
	// 种子名: [Dynamis One] [Oshi no Ko] - 26 (ABEMA 1920x1080 AVC AAC MP4) [8DF340A3].mp4
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	dlClient := setupMockClient()
	r := New(nil, dlClient)

	anime := &model.Anime{
		Title:  "我推的孩子",
		Season: 2,
	}
	torrent := &model.Torrent{
		DownloadUID: "1317e47882474c771e29ed2271b282fbfb56e7d2",
		Name:        "[Dynamis One] [Oshi no Ko] - 26 (ABEMA 1920x1080 AVC AAC MP4) [8DF340A3].mp4",
		Anime:       anime,
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	// 验证文件是否已重命名
	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: torrent.DownloadUID, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	want := "我推的孩子 S02E26.mp4"
	if files[0].Key != want {
		t.Errorf("renamed file = %q, want %q", files[0].Key, want)
	}
}

func TestRename_SingleFileWithYearAndGroup(t *testing.T) {
	// 同一个种子,但开启年份和字幕组，且优先采用 CustomTitle
	Init(&conf.BangumiRenameConfig{
		Year:  true,
		Group: true,
	})

	dlClient := setupMockClient()
	r := New(nil, dlClient)

	anime := &model.Anime{
		Title:       "【我推的孩子】",
		CustomTitle: "我推的孩子",
		Season:      2,
		Year:        "2024",
	}
	torrent := &model.Torrent{
		DownloadUID: "1317e47882474c771e29ed2271b282fbfb56e7d2",
		Name:        "[Dynamis One] [Oshi no Ko] - 26 (ABEMA 1920x1080 AVC AAC MP4) [8DF340A3].mp4",
		Anime:       anime,
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: torrent.DownloadUID, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	// Dynamis One 不在已知字幕组列表中, 但 parser 通过 fallback 取第一个 token 作为 group
	want := "我推的孩子 (2024) S02E26 - Dynamis One.mp4"
	if files[0].Key != want {
		t.Errorf("renamed file = %q, want %q", files[0].Key, want)
	}
}

func TestRename_MultipleFiles_UpdatesEpisodeProgress(t *testing.T) {
	// 与游戏中心的少女异文化交流的故事, 12集合集
	// 验证重命名全部 12 集后，episodes 单集进度表同步点亮 1..12 集
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	dsn := ":memory:"
	db, err := database.NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB error: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	anime, err := db.Anime.CreateOrMerge(ctx, &model.Anime{
		Title:         "与游戏中心的少女异文化交流的故事",
		Season:        1,
		TotalEpisodes: 12,
	})
	if err != nil {
		t.Fatalf("CreateOrMerge anime: %v", err)
	}

	dlClient := setupMockClient()
	r := New(db, dlClient)

	torrent := &model.Torrent{
		Link:        "magnet:?xt=urn:btih:e0a951e431269be7b556101447fbdf9d0842d72f",
		AnimeID:     model.UintPtr(anime.ID),
		Anime:       anime,
		DownloadUID: "e0a951e431269be7b556101447fbdf9d0842d72f",
		Name:        "[三明治摆烂组&Prejudice-Studio] 与游戏中心的少女异文化交流的故事 [01-12 合集]",
	}
	if err := db.Torrent.Create(ctx, torrent); err != nil {
		t.Fatalf("Create torrent: %v", err)
	}

	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: torrent.DownloadUID, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	if len(files) != 12 {
		t.Fatalf("expected 12 files, got %d", len(files))
	}

	seen := make(map[string]bool)
	for _, f := range files {
		seen[f.Key] = true
	}
	for ep := 1; ep <= 12; ep++ {
		want := fmt.Sprintf("与游戏中心的少女异文化交流的故事 S01E%02d.mp4", ep)
		if !seen[want] {
			t.Errorf("missing expected file %q", want)
		}
	}

	counts, err := db.Episode.CountDownloadedByAnimeIDs(ctx, []uint{anime.ID})
	if err != nil || counts[anime.ID] != 12 {
		t.Fatalf("CountDownloadedByAnimeIDs = (%v, %v), want 12 downloaded episodes", counts, err)
	}
}

func TestRename_WithSubscriptionOffset(t *testing.T) {
	// 模拟第二季偏移量场景: 种子里集数是14, Subscription.Offset=-12 后变成 E02
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	mockDownloader := download.NewMockDownloader()
	mockConfig := &conf.DownloaderConfig{
		SavePath: "",
		Type:     "mock",
	}
	mockDownloader.Init(mockConfig)

	dlClient := download.NewDownloadClient()
	dlClient.Init(mockConfig)
	dlClient.Downloader = mockDownloader

	hash := "abc123test"
	mockDownloader.AddMockTorrent(hash, &download.TorrentDownloadInfo{
		SavePath: "转生贵族靠鉴定技能一飞冲天/Season 2",
		Status:   download.DownloadStatusCompleted,
	}, []string{
		"[ANi] 转生贵族靠鉴定技能一飞冲天 - 14 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4",
	})

	r := New(nil, dlClient)
	anime := &model.Anime{
		Title:  "转生贵族靠鉴定技能一飞冲天",
		Season: 2,
	}
	sub := &model.Subscription{
		Subgroup: "ANi",
		Offset:   -12,
	}
	torrent := &model.Torrent{
		DownloadUID:  hash,
		Name:         "[ANi] 转生贵族靠鉴定技能一飞冲天 - 14 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4",
		Anime:        anime,
		Subscription: sub,
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: hash, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	want := "转生贵族靠鉴定技能一飞冲天 S02E02.mp4"
	if len(files) != 1 || files[0].Key != want {
		t.Errorf("renamed file = %+v, want %q", files, want)
	}
}

func TestRename_NilAnime_FallbackToGetAnime(t *testing.T) {
	// anime 为 nil 时, Rename 会调用 getAnime 从路径解析
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	dlClient := setupMockClient()
	r := New(nil, dlClient)

	torrent := &model.Torrent{
		DownloadUID: "1317e47882474c771e29ed2271b282fbfb56e7d2",
		Name:        "[Dynamis One] [Oshi no Ko] - 26 (ABEMA 1920x1080 AVC AAC MP4) [8DF340A3].mp4",
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: torrent.DownloadUID})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	want := "我推的孩子 S02E26.mp4"
	if len(files) != 1 || files[0].Key != want {
		t.Errorf("renamed file = %q, want %q", files[0].Key, want)
	}
}

func TestRename_SkipSameFilename(t *testing.T) {
	// 如果新路径和旧路径相同, 应该幂等保持不变
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	mockDownloader := download.NewMockDownloader()
	mockConfig := &conf.DownloaderConfig{
		SavePath: "",
		Type:     "mock",
	}
	mockDownloader.Init(mockConfig)

	dlClient := download.NewDownloadClient()
	dlClient.Init(mockConfig)
	dlClient.Downloader = mockDownloader

	alreadyRenamed := "败犬女主太多了 S01E02.mp4"
	hash := "skip_same_test"
	mockDownloader.AddMockTorrent(hash, &download.TorrentDownloadInfo{
		SavePath: "败犬女主太多了/Season 1",
		Status:   download.DownloadStatusCompleted,
	}, []string{alreadyRenamed})

	r := New(nil, dlClient)
	anime := &model.Anime{
		Title:  "败犬女主太多了",
		Season: 1,
	}
	torrent := &model.Torrent{
		DownloadUID: hash,
		Name:        alreadyRenamed,
		Anime:       anime,
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: hash, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	if files[0].Key != alreadyRenamed {
		t.Errorf("file should not be renamed, got %q", files[0].Key)
	}
}

func TestRename_SkipPoint5(t *testing.T) {
	// 0.5 特别篇文件应跳过重命名
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	mockDownloader := download.NewMockDownloader()
	mockConfig := &conf.DownloaderConfig{
		SavePath: "",
		Type:     "mock",
	}
	mockDownloader.Init(mockConfig)

	dlClient := download.NewDownloadClient()
	dlClient.Init(mockConfig)
	dlClient.Downloader = mockDownloader

	point5File := "[LoliHouse] 关于我转生变成史莱姆这档事 第三季 / Tensei Shitara Slime Datta Ken 3rd Season - 17.5(65.5) [WebRip 1080p HEVC-10bit AAC][简繁内封字幕].mkv"
	hash := "skip_point5_test"
	mockDownloader.AddMockTorrent(hash, &download.TorrentDownloadInfo{
		SavePath: "关于我转生变成史莱姆这档事/Season 3",
		Status:   download.DownloadStatusCompleted,
	}, []string{point5File})

	r := New(nil, dlClient)
	anime := &model.Anime{
		Title:  "关于我转生变成史莱姆这档事",
		Season: 3,
	}
	torrent := &model.Torrent{
		DownloadUID: hash,
		Name:        point5File,
		Anime:       anime,
	}

	ctx := context.Background()
	if err := r.Rename(ctx, torrent); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}

	files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: hash, SavePath: anime.SavePath()})
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}

	if len(files) != 1 || files[0].Key != point5File {
		t.Errorf("0.5 episode file should not be renamed, got %+v", files)
	}
}

func TestRename_MixedSubGroups(t *testing.T) {
	// 测试不同字幕组格式的种子重命名
	Init(&conf.BangumiRenameConfig{
		Year:  true,
		Group: true,
	})

	mockDownloader := download.NewMockDownloader()
	mockConfig := &conf.DownloaderConfig{
		SavePath: "",
		Type:     "mock",
	}
	mockDownloader.Init(mockConfig)

	dlClient := download.NewDownloadClient()
	dlClient.Init(mockConfig)
	dlClient.Downloader = mockDownloader

	tests := []struct {
		name     string
		hash     string
		file     string
		anime    *model.Anime
		wantFile string
	}{
		{
			name: "ANi字幕组-败犬女主太多了",
			hash: "test_ani_makeine",
			file: "[ANi] 败犬女主太多了！ - 02 [1080p][Baha][WEB-DL][AAC AVC][CHT].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
				Year:   "2024",
			},
			wantFile: "败犬女主太多了 (2024) S01E02 - ANi.mp4",
		},
		{
			name: "Lilith-Raws-我的英雄学院",
			hash: "test_lilith_mha",
			file: "[Lilith-Raws] 我的英雄学院 第七季 - 08 [Baha][WEB-DL][1080p].mp4",
			anime: &model.Anime{
				Title:  "我的英雄学院",
				Season: 7,
				Year:   "2024",
			},
			wantFile: "我的英雄学院 (2024) S07E08 - Lilith-Raws.mp4",
		},
		{
			// Skymoon-Raws 不在已知字幕组列表中, 但通过 fallback 取第一个 token 作为 group
			name: "Skymoon-Raws-SPY×FAMILY",
			hash: "test_skymoon_spy",
			file: "[Skymoon-Raws] SPY×FAMILY Season 3 - 41 [ViuTV][WEB-DL][CHT][SRT][1080p][AVC AAC].mkv",
			anime: &model.Anime{
				Title:  "SPY×FAMILY",
				Season: 3,
				Year:   "2025",
			},
			wantFile: "SPY×FAMILY (2025) S03E41 - Skymoon-Raws.mkv",
		},
		{
			name: "樱桃花字幕组-Rock wa Lady",
			hash: "test_sakura_rock",
			file: "[樱桃花字幕组] Rock wa Lady no Tashinami deshite - 02（1080P） [B7ADB92B].mp4",
			anime: &model.Anime{
				Title:  "淑女养成摇滚",
				Season: 1,
				Year:   "2025",
			},
			wantFile: "淑女养成摇滚 (2025) S01E02 - 樱桃花字幕组.mp4",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockDownloader.AddMockTorrent(tt.hash, &download.TorrentDownloadInfo{
				SavePath: tt.anime.Title + "/Season 1",
				Status:   download.DownloadStatusCompleted,
			}, []string{tt.file})

			r := New(nil, dlClient)
			torrent := &model.Torrent{
				DownloadUID: tt.hash,
				Name:        tt.file,
				Anime:       tt.anime,
			}

			ctx := context.Background()
			if err := r.Rename(ctx, torrent); err != nil {
				t.Fatalf("Rename() error = %v", err)
			}

			files, err := dlClient.ListFiles(ctx, download.TorrentRef{Hash: tt.hash, SavePath: tt.anime.SavePath()})
			if err != nil {
				t.Fatalf("ListFiles() error = %v", err)
			}

			if len(files) != 1 || files[0].Key != tt.wantFile {
				t.Errorf("renamed file = %+v, want %q", files, tt.wantFile)
			}
		})
	}
}
