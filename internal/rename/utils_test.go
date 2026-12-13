package rename

import (
	"context"
	"testing"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
)

func TestGenPath(t *testing.T) {
	tests := []struct {
		name        string
		torrentName string
		anime       *model.Anime
		offset      int
		config      *conf.BangumiRenameConfig
		wantPath    string
		wantEpisode int
	}{
		{
			name:        "基础情况-只有标题季度集数",
			torrentName: "[ANi] 败犬女主太多了！ - 02 [1080p][Baha][WEB-DL][AAC AVC][CHT].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
			},
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: false,
			},
			wantPath:    "败犬女主太多了 S01E02.mp4",
			wantEpisode: 2,
		},
		{
			name:        "带年份",
			torrentName: "[Nekomoe kissaten][Makeine][02][1080p][JPSC].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
				Year:   "2024",
			},
			config: &conf.BangumiRenameConfig{
				Year:  true,
				Group: false,
			},
			wantPath:    "败犬女主太多了 (2024) S01E02.mp4",
			wantEpisode: 2,
		},
		{
			name:        "带字幕组",
			torrentName: "[ANi] 败犬女主太多了！ - 03 [1080p][Baha][WEB-DL][AAC AVC][CHT].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
			},
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: true,
			},
			wantPath:    "败犬女主太多了 S01E03 - ANi.mp4",
			wantEpisode: 3,
		},
		{
			name:        "带年份和字幕组",
			torrentName: "[ANi] 败犬女主太多了！ - 04 [1080p][Baha][WEB-DL][AAC AVC][CHT].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
				Year:   "2024",
			},
			config: &conf.BangumiRenameConfig{
				Year:  true,
				Group: true,
			},
			wantPath:    "败犬女主太多了 (2024) S01E04 - ANi.mp4",
			wantEpisode: 4,
		},
		{
			name:        "带偏移量",
			torrentName: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 2,
			},
			offset: 12,
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: false,
			},
			wantPath:    "败犬女主太多了 S02E14.mp4",
			wantEpisode: 2,
		},
		{
			name:        "mkv扩展名",
			torrentName: "[Nekomoe kissaten][Makeine][05][1080p][JPSC].mkv",
			anime: &model.Anime{
				Title:  "败犬女主太多了",
				Season: 1,
			},
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: false,
			},
			wantPath:    "败犬女主太多了 S01E05.mkv",
			wantEpisode: 5,
		},
		{
			name:        "两位数以上集数",
			torrentName: "[ANi] 海贼王 - 1120 [1080p].mp4",
			anime: &model.Anime{
				Title:  "海贼王",
				Season: 1,
			},
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: false,
			},
			wantPath:    "海贼王 S01E1120.mp4",
			wantEpisode: 1120,
		},
		{
			name:        "年份配置开启但番剧没有年份",
			torrentName: "[ANi] 测试番剧 - 01 [1080p].mp4",
			anime: &model.Anime{
				Title:  "测试番剧",
				Season: 1,
				Year:   "",
			},
			config: &conf.BangumiRenameConfig{
				Year:  true,
				Group: false,
			},
			wantPath:    "测试番剧 S01E01.mp4",
			wantEpisode: 1,
		},
		{
			name:        "多季度番剧",
			torrentName: "[Lilith-Raws] 我的英雄学院 第七季 - 08 [Baha][WEB-DL][1080p].mp4",
			anime: &model.Anime{
				Title:  "我的英雄学院",
				Season: 7,
			},
			config: &conf.BangumiRenameConfig{
				Year:  false,
				Group: false,
			},
			wantPath:    "我的英雄学院 S07E08.mp4",
			wantEpisode: 8,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Init(tt.config)

			meta, gotPath := GenPath(tt.torrentName, tt.anime, tt.offset)

			if gotPath != tt.wantPath {
				t.Errorf("GenPath() path = %q, want %q", gotPath, tt.wantPath)
			}

			if meta.Episode != tt.wantEpisode {
				t.Errorf("GenPath() episode = %d, want %d", meta.Episode, tt.wantEpisode)
			}
		})
	}
}

func TestGenPath_ParseFailed(t *testing.T) {
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	// 测试无法解析单集集数的情况 - 合集类型 Collection 为 true 且 Episode 为 0
	torrentName := "[字幕组] 番剧名 [全集][1080p].mp4"
	anime := &model.Anime{
		Title:  "测试番剧",
		Season: 1,
	}

	meta, gotPath := GenPath(torrentName, anime, 0)

	if gotPath != "" {
		t.Errorf("GenPath() with invalid torrent name should return empty path, got %q", gotPath)
	}

	if meta != (parser.TitleMeta{}) {
		t.Errorf("GenPath() with invalid torrent name should return zero meta, got %+v", meta)
	}
}

func TestGenPath_NegativeOffset(t *testing.T) {
	Init(&conf.BangumiRenameConfig{
		Year:  false,
		Group: false,
	})

	torrentName := "[ANi] 转生贵族靠鉴定技能一飞冲天 - 14 [1080p].mp4"
	anime := &model.Anime{
		Title:  "转生贵族靠鉴定技能一飞冲天",
		Season: 2,
	}

	meta, gotPath := GenPath(torrentName, anime, -12)

	wantPath := "转生贵族靠鉴定技能一飞冲天 S02E02.mp4"
	if gotPath != wantPath {
		t.Errorf("GenPath() path = %q, want %q", gotPath, wantPath)
	}

	if meta.Episode != 14 {
		t.Errorf("GenPath() raw episode = %d, want 14", meta.Episode)
	}

	// 偏移后集数小于等于 0 时应拒绝生成非法文件名（如 S02E00 / S02E-1）
	invalidMeta, invalidPath := GenPath(torrentName, anime, -14)
	if invalidPath != "" || invalidMeta != (parser.TitleMeta{}) {
		t.Errorf("GenPath() with non-positive shifted episode = (%+v, %q), want zero result", invalidMeta, invalidPath)
	}
}

func TestGetAnime(t *testing.T) {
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
		name          string
		torrent       *model.Torrent
		wantAnimeName string
		wantSeason    int
		wantErr       bool
	}{
		{
			name: "我推的孩子-Season2",
			torrent: &model.Torrent{
				DownloadUID: "1317e47882474c771e29ed2271b282fbfb56e7d2",
				Name:        "[Dynamis One] [Oshi no Ko] - 26",
			},
			wantAnimeName: "我推的孩子",
			wantSeason:    2,
			wantErr:       false,
		},
		{
			name: "与游戏中心的少女异文化交流的故事-Season1",
			torrent: &model.Torrent{
				DownloadUID: "e0a951e431269be7b556101447fbdf9d0842d72f",
				Name:        "与游戏中心的少女异文化交流的故事",
			},
			wantAnimeName: "与游戏中心的少女异文化交流的故事",
			wantSeason:    1,
			wantErr:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(nil, dlClient)
			anime, err := r.GetAnime(context.Background(), tt.torrent)

			if (err != nil) != tt.wantErr {
				t.Errorf("GetAnime() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if err == nil {
				if anime.EffectiveTitle() != tt.wantAnimeName {
					t.Errorf("GetAnime() EffectiveTitle = %q, want %q", anime.EffectiveTitle(), tt.wantAnimeName)
				}
				if anime.Season != tt.wantSeason {
					t.Errorf("GetAnime() Season = %d, want %d", anime.Season, tt.wantSeason)
				}
			}
		})
	}
}
