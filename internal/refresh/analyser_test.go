package refresh

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
)

func TestFilter_torrent(t *testing.T) {
	tests := []struct {
		name     string
		torrent  model.Torrent
		bangumi  model.Bangumi
		expected bool
	}{
		{
			name: "exclude false",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 1080p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			bangumi: model.Bangumi{
				ExcludeFilter: "1080p,meow",
			},
			expected: false,
		},
		{
			name: "exclude true",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 720p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			bangumi: model.Bangumi{
				ExcludeFilter: "1080p,meow",
			},
			expected: true,
		},
		{
			name: "include true",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 1080p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			bangumi: model.Bangumi{
				IncludeFilter: "1080p,meow",
			},
			expected: true,
		},
		{
			name: "include false",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 720p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			bangumi: model.Bangumi{
				IncludeFilter: "1080p,meow",
			},
			expected: false,
		},
		{
			name: "include empty",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 720p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			bangumi:  model.Bangumi{},
			expected: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FilterTorrent(&tt.torrent, tt.bangumi.IncludeFilter, tt.bangumi.ExcludeFilter)
			if result != tt.expected {
				t.Errorf("Filter_torrent() = %v, want %v,torrent name %s", result, tt.expected, tt.torrent.Name)
			}
		})
	}
}

func TestTorrentToBangumi(t *testing.T) {
	// ID: 0
	// 中文名: 弹珠汽水瓶里的千岁同学
	// 季度: 0
	// 解析器:
	// RSS链接: https://mikanani.me/RSS/Search?searchstr=ANI
	// 封面链接: https://mikanani.me/images/Bangumi/202510/37749647.jpg
	// Tmdb信息:
	//  TmdbID: 261343,
	//  Title: Chitose Is in the Ramune Bottle,
	//  Year: 2025,
	//  OriginalTitle: 千歳くんはラムネ瓶のなか,
	//  AirDate: 2025-10-07,
	//  EpisodeCount: 13,
	//  Season: 1,
	//  PosterLink: https://image.tmdb.org/t/p/w780/7tpcFkOpLcWkJU6mV5ooJyHA3DR.jpg,
	//  VoteAverage: 5.50
	// MikanID:
	// MikanID: 3774,
	//  OfficialTitle: 弹珠汽水瓶里的千岁同学,
	//  Season: 1,
	//  PosterLink: https://mikanani.me/images/Bangumi/202510/37749647.jpg
	tests := []struct {
		name        string
		torrent     model.Torrent
		rss         model.RSSItem
		wantBangumi *model.Bangumi
	}{
		{
			name: "test1",
			torrent: model.Torrent{
				Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
				Link:      "magnet:?xt=urn:btih:EXAMPLE1",
				Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
			},
			rss: model.RSSItem{
				Name: "Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学",
				Link:  "https://mikanani.me/RSS/Search?searchstr=ANI",
			},
			wantBangumi: &model.Bangumi{
				OfficialTitle: "弹珠汽水瓶里的千岁同学",
				RSSLink:       "https://mikanani.me/RSS/Search?searchstr=ANI",
				Year:          "2025",
				Season:        1,
				PosterLink:    "https://mikanani.me/images/Bangumi/202510/37749647.jpg",
				MikanItem: &model.MikanItem{
					ID:            3774,
					OfficialTitle: "弹珠汽水瓶里的千岁同学",
					Season:        1,
					PosterLink:    "https://mikanani.me/images/Bangumi/202510/37749647.jpg",
				},
				TmdbItem: &model.TmdbItem{
					ID:            261343,
					Title:         "弹珠汽水瓶里的千岁同学",
					Year:          "2025",
					OriginalTitle: "千歳くんはラムネ瓶のなか",
					AirDate:       "2025-10-07",
					EpisodeCount:  13,
					Season:        1,
					PosterLink:    "https://image.tmdb.org/t/p/w780/7tpcFkOpLcWkJU6mV5ooJyHA3DR.jpg",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotBangumi,err := TorrentToBangumi(context.Background(), &tt.torrent, tt.rss.Link)
			if err != nil {
				t.Errorf("TorrentToBangumi() error = %v, want nil", err)
				return
			}
			if gotBangumi == nil {
				t.Errorf("TorrentToBangumi() = nil, want non-nil")
				return
			}
			if gotBangumi.OfficialTitle != tt.wantBangumi.OfficialTitle {
				t.Errorf("OfficialTitle = %v, want %v", gotBangumi.OfficialTitle, tt.wantBangumi.OfficialTitle)
			}
			if gotBangumi.RSSLink != tt.wantBangumi.RSSLink {
				t.Errorf("RssLink = %v, want %v", gotBangumi.RSSLink, tt.wantBangumi.RSSLink)
			}
			if gotBangumi.Year != tt.wantBangumi.Year {
				t.Errorf("Year = %v, want %v", gotBangumi.Year, tt.wantBangumi.Year)
			}
			if gotBangumi.Season != tt.wantBangumi.Season {
				t.Errorf("Season = %v, want %v", gotBangumi.Season, tt.wantBangumi.Season)
			}
			if gotBangumi.PosterLink != tt.wantBangumi.PosterLink {
				t.Errorf("PosterLink = %v, want %v", gotBangumi.PosterLink, tt.wantBangumi.PosterLink)
			}
			if gotBangumi.MikanItem == nil {
				t.Errorf("MikanItem = nil, want non-nil")
			} else {
				if gotBangumi.MikanItem.ID != tt.wantBangumi.MikanItem.ID {
					t.Errorf("MikanItem.ID = %v, want %v", gotBangumi.MikanItem.ID, tt.wantBangumi.MikanItem.ID)
				}
				if gotBangumi.MikanItem.OfficialTitle != tt.wantBangumi.MikanItem.OfficialTitle {
					t.Errorf("MikanItem.OfficialTitle = %v, want %v", gotBangumi.MikanItem.OfficialTitle, tt.wantBangumi.MikanItem.OfficialTitle)
				}
			}
			if gotBangumi.TmdbItem == nil {
				t.Errorf("TmdbItem = nil, want non-nil")
			} else {
				if gotBangumi.TmdbItem.ID != tt.wantBangumi.TmdbItem.ID {
					t.Errorf("TmdbItem.ID = %v, want %v", gotBangumi.TmdbItem.ID, tt.wantBangumi.TmdbItem.ID)
				}
				if gotBangumi.TmdbItem.Title != tt.wantBangumi.TmdbItem.Title {
					t.Errorf("TmdbItem.Title = %v, want %v", gotBangumi.TmdbItem.Title, tt.wantBangumi.TmdbItem.Title)
				}
			}
		})
	}
}

func TestAbortAnalyse(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"暂时性错误中止", apperrors.Mark(errors.New("timeout"), apperrors.ErrTransient), true},
		{"配置错误中止", fmt.Errorf("TMDB search: %w", apperrors.Mark(errors.New("HTTP 401"), apperrors.ErrConfig)), true},
		{"ctx取消中止", context.Canceled, true},
		{"未收录降级", apperrors.Mark(errors.New("HTTP 404"), apperrors.ErrNotFound), false},
		{"解析失败降级", errors.New("RSS link not found"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := abortAnalyse(tt.err); got != tt.want {
				t.Fatalf("abortAnalyse(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestTorrentToBangumi_MikanNotFoundFallsBackToTMDB(t *testing.T) {
	// Mikan 页面未登记在 TestMain fixtures 中，返回 404（ErrNotFound），应降级到 TMDB 而不是中止
	torrent := &model.Torrent{
		Name:     "[ANi] 败犬女主太多了！ - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:MIKAN404",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	}

	b, err := TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
	if err != nil {
		t.Fatalf("TorrentToBangumi() error = %v, want nil", err)
	}
	if b.MikanItem != nil {
		t.Errorf("MikanItem = %+v, want nil", b.MikanItem)
	}
	if b.TmdbItem == nil || b.TmdbItem.ID != 241535 {
		t.Errorf("TmdbItem = %+v, want TMDB 241535", b.TmdbItem)
	}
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
		Link:      "magnet:?xt=urn:btih:EXAMPLE1",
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
		t.Errorf("RRSSLink = %v, want %v", bangumi.RSSLink, rssLink)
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

func TestBangumiSources_ToBangumi(t *testing.T) {
	mikanItem := &model.MikanItem{
		ID:            3774,
		OfficialTitle: "弹珠汽水瓶里的千岁同学",
		Season:        1,
		PosterLink:    "https://mikanani.me/images/Bangumi/202510/37749647.jpg",
	}
	tmdbItem := &model.TmdbItem{
		ID:         261343,
		Title:      "千岁同学在弹珠汽水瓶里面",
		Year:       "2025",
		Season:     2,
		PosterLink: "https://image.tmdb.org/t/p/w780/tmdb_poster.jpg",
	}

	tests := []struct {
		name       string
		src        bangumiSources
		wantTitle  string
		wantPoster string
		wantSeason int
		wantYear   string
	}{
		{
			name: "Mikan与TMDB均有：标题封面优先Mikan，季度年份以TMDB为准",
			src: bangumiSources{
				meta:  &model.EpisodeMetadata{Title: "本地标题", Season: 1},
				mikan: mikanItem,
				tmdb:  tmdbItem,
			},
			wantTitle:  mikanItem.OfficialTitle,
			wantPoster: mikanItem.PosterLink,
			wantSeason: tmdbItem.Season,
			wantYear:   tmdbItem.Year,
		},
		{
			name: "仅TMDB（新番早期Mikan未收录）",
			src: bangumiSources{
				meta: &model.EpisodeMetadata{Title: "本地标题", Season: 1},
				tmdb: tmdbItem,
			},
			wantTitle:  tmdbItem.Title,
			wantPoster: tmdbItem.PosterLink,
			wantSeason: tmdbItem.Season,
			wantYear:   tmdbItem.Year,
		},
		{
			name: "仅Mikan（TMDB未收录）",
			src: bangumiSources{
				meta:  &model.EpisodeMetadata{Title: "本地标题", Season: 3},
				mikan: mikanItem,
			},
			wantTitle:  mikanItem.OfficialTitle,
			wantPoster: mikanItem.PosterLink,
			wantSeason: mikanItem.Season,
			wantYear:   "",
		},
		{
			name: "外部源均缺失，回退本地解析结果",
			src: bangumiSources{
				meta: &model.EpisodeMetadata{Title: "本地标题", Season: 2},
			},
			wantTitle:  "本地标题",
			wantPoster: "",
			wantSeason: 2,
			wantYear:   "",
		},
		{
			name: "所有季度均为0时默认第1季",
			src: bangumiSources{
				meta: &model.EpisodeMetadata{Title: "本地标题", Season: 0},
			},
			wantTitle:  "本地标题",
			wantPoster: "",
			wantSeason: 1,
			wantYear:   "",
		},
	}

	const rssLink = "https://mikanani.me/RSS/test"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.src.toBangumi(rssLink)
			if got.OfficialTitle != tt.wantTitle {
				t.Errorf("OfficialTitle = %q, want %q", got.OfficialTitle, tt.wantTitle)
			}
			if got.PosterLink != tt.wantPoster {
				t.Errorf("PosterLink = %q, want %q", got.PosterLink, tt.wantPoster)
			}
			if got.Season != tt.wantSeason {
				t.Errorf("Season = %d, want %d", got.Season, tt.wantSeason)
			}
			if got.Year != tt.wantYear {
				t.Errorf("Year = %q, want %q", got.Year, tt.wantYear)
			}
			if got.RSSLink != rssLink {
				t.Errorf("RSSLink = %q, want %q", got.RSSLink, rssLink)
			}
			if len(got.EpisodeMetadata) != 1 || got.EpisodeMetadata[0].Title != tt.src.meta.Title {
				t.Errorf("EpisodeMetadata = %+v, want [%+v]", got.EpisodeMetadata, *tt.src.meta)
			}
		})
	}
}

func TestTorrentToBangumi_AllExternalNotFoundFallsBackToMeta(t *testing.T) {
	// Mikan 与 TMDB 均未登记在 fixtures 中，返回 404，应降级使用本地种子名解析结果
	torrent := &model.Torrent{
		Name:     "[ANi] 未收录测试番剧 - 01 [1080P][WEB-DL][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:BOTH404",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	}

	b, err := TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
	if err != nil {
		t.Fatalf("TorrentToBangumi() error = %v, want nil", err)
	}
	if b == nil {
		t.Fatal("TorrentToBangumi() = nil, want non-nil")
	}
	if b.MikanItem != nil || b.TmdbItem != nil {
		t.Errorf("expected nil MikanItem and TmdbItem, got mikan=%+v, tmdb=%+v", b.MikanItem, b.TmdbItem)
	}
	if b.OfficialTitle != "未收录测试番剧" {
		t.Errorf("OfficialTitle = %q, want %q", b.OfficialTitle, "未收录测试番剧")
	}
	if b.Season != 1 {
		t.Errorf("Season = %d, want 1", b.Season)
	}
}

func TestTorrentToBangumi_CanceledAborts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	torrent := &model.Torrent{
		Name:     "[ANi] 败犬女主太多了！ - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:CANCELED",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	}

	b, err := TorrentToBangumi(ctx, torrent, "https://mikanani.me/RSS/test")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("TorrentToBangumi() error = %v, want context.Canceled", err)
	}
	if b != nil {
		t.Errorf("TorrentToBangumi() = %+v, want nil on abort", b)
	}
}
