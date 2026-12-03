package parser

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/model"
)

//go:embed testdata/mikan_3774_ep02.html
var mikan3774Ep02HTML []byte

//go:embed testdata/tmdb_search_chitose.json
var tmdbSearchChitose []byte

//go:embed testdata/tmdb_info_261343.json
var tmdbInfo261343 []byte

func TestFilterTorrent(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			result := FilterTorrent(&tt.torrent, tt.bangumi.IncludeFilter, tt.bangumi.ExcludeFilter)
			if result != tt.expected {
				t.Errorf("FilterTorrent() = %v, want %v, torrent name %s", result, tt.expected, tt.torrent.Name)
			}
		})
	}
}

func TestTorrentToBangumi(t *testing.T) {
	t.Parallel()
	const chitoseHomepage = "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff"

	p := newTestParser(t, map[string][]byte{
		chitoseHomepage:            mikan3774Ep02HTML,
		SearchURL("弹珠汽水瓶里的千岁同学"): tmdbSearchChitose,
		InfoURL(261343, "zh"):      tmdbInfo261343,
	}, &conf.RssParserConfig{
		Include: []string{"1080P"},
		Filter:  []string{"合集"},
	})

	torrent := model.Torrent{
		Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:EXAMPLE1",
		Homepage: chitoseHomepage,
	}
	const rssLink = "https://mikanani.me/RSS/Search?searchstr=ANI"

	gotBangumi, err := p.TorrentToBangumi(context.Background(), &torrent, rssLink)
	if err != nil {
		t.Fatalf("TorrentToBangumi() error = %v, want nil", err)
	}
	if gotBangumi == nil {
		t.Fatal("TorrentToBangumi() = nil, want non-nil")
	}
	if gotBangumi.OfficialTitle != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("OfficialTitle = %v, want 弹珠汽水瓶里的千岁同学", gotBangumi.OfficialTitle)
	}
	if gotBangumi.RSSLink != rssLink {
		t.Errorf("RSSLink = %v, want %v", gotBangumi.RSSLink, rssLink)
	}
	if gotBangumi.Year != "2025" {
		t.Errorf("Year = %v, want 2025", gotBangumi.Year)
	}
	if gotBangumi.Season != 1 {
		t.Errorf("Season = %v, want 1", gotBangumi.Season)
	}
	if gotBangumi.PosterLink != "https://mikanani.me/images/Bangumi/202510/37749647.jpg" {
		t.Errorf("PosterLink = %v, want Mikan poster", gotBangumi.PosterLink)
	}
	if gotBangumi.IncludeFilter != "1080P" || gotBangumi.ExcludeFilter != "合集" {
		t.Errorf("filters = (%q, %q), want (1080P, 合集)", gotBangumi.IncludeFilter, gotBangumi.ExcludeFilter)
	}
	if gotBangumi.MikanItem == nil || gotBangumi.MikanItem.ID != 3774 || gotBangumi.MikanItem.OfficialTitle != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("MikanItem = %+v, want ID 3774", gotBangumi.MikanItem)
	}
	if gotBangumi.TmdbItem == nil || gotBangumi.TmdbItem.ID != 261343 || gotBangumi.TmdbItem.Title != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("TmdbItem = %+v, want ID 261343", gotBangumi.TmdbItem)
	}
}

func TestAbortAnalyse(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			if got := abortAnalyse(tt.err); got != tt.want {
				t.Fatalf("abortAnalyse(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestTorrentToBangumi_MikanNotFoundFallsBackToTMDB(t *testing.T) {
	t.Parallel()
	// Mikan 页面未登记在 fixtures 中，返回 404（ErrNotFound），应降级到 TMDB 而不是中止
	p := newTestParser(t, map[string][]byte{
		SearchURL("狼与香辛料"):   tmdbSearchWolf,
		InfoURL(229676, "zh"): tmdbInfo229676,
	}, nil)

	torrent := &model.Torrent{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:MIKAN404",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	}

	b, err := p.TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
	if err != nil {
		t.Fatalf("TorrentToBangumi() error = %v, want nil", err)
	}
	if b.MikanItem != nil {
		t.Errorf("MikanItem = %+v, want nil", b.MikanItem)
	}
	if b.TmdbItem == nil || b.TmdbItem.ID != 229676 {
		t.Errorf("TmdbItem = %+v, want TMDB 229676", b.TmdbItem)
	}
}

func TestTorrentToBangumi_AllExternalNotFoundFallsBackToMeta(t *testing.T) {
	t.Parallel()
	// Mikan 与 TMDB 均返回 404，应降级使用本地种子名解析结果
	p := newTestParser(t, nil, nil)

	torrent := &model.Torrent{
		Name:     "[ANi] 未收录测试番剧 - 01 [1080P][WEB-DL][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:BOTH404",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	}

	b, err := p.TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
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

func TestTorrentToBangumi_TMDBUnauthorizedAborts(t *testing.T) {
	t.Parallel()
	const chitoseHomepage = "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff"

	// Mikan 正常返回，但 TMDB 返回 401（API key 无效 -> ErrConfig），必须中止而不能静默降级
	p := newTestParserWithHandler(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == chitoseHomepage {
			return httpResponse(http.StatusOK, mikan3774Ep02HTML), nil
		}
		return httpResponse(http.StatusUnauthorized, []byte(`{"status_code":7,"status_message":"Invalid API key"}`)), nil
	}, nil)

	torrent := &model.Torrent{
		Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:TMDB401",
		Homepage: chitoseHomepage,
	}

	b, err := p.TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
	if !errors.Is(err, apperrors.ErrConfig) {
		t.Fatalf("TorrentToBangumi() error = %v, want ErrConfig", err)
	}
	if b != nil {
		t.Errorf("TorrentToBangumi() = %+v, want nil on ErrConfig abort", b)
	}
}

func TestTorrentToBangumi_MikanServerErrorAborts(t *testing.T) {
	t.Parallel()
	// Mikan 返回 500（站点暂时性故障 -> ErrTransient），应中止并等待下轮重试，避免降级入库
	p := newTestParserWithHandler(t, func(req *http.Request) (*http.Response, error) {
		return httpResponse(http.StatusInternalServerError, nil), nil
	}, nil)

	torrent := &model.Torrent{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:MIKAN500",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	}

	b, err := p.TorrentToBangumi(context.Background(), torrent, "https://mikanani.me/RSS/test")
	if err == nil || !apperrors.IsRetryable(err) {
		t.Fatalf("TorrentToBangumi() error = %v, want retryable ErrTransient", err)
	}
	if b != nil {
		t.Errorf("TorrentToBangumi() = %+v, want nil on transient abort", b)
	}
}

func TestTorrentToBangumi_CanceledAborts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestParser(t, nil, nil)
	torrent := &model.Torrent{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Link:     "magnet:?xt=urn:btih:CANCELED",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	}

	b, err := p.TorrentToBangumi(ctx, torrent, "https://mikanani.me/RSS/test")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("TorrentToBangumi() error = %v, want context.Canceled", err)
	}
	if b != nil {
		t.Errorf("TorrentToBangumi() = %+v, want nil on abort", b)
	}
}

func TestBangumiSources_ToBangumi(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			got := tt.src.toBangumi(rssLink, "1080P", "合集")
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
			if got.IncludeFilter != "1080P" || got.ExcludeFilter != "合集" {
				t.Errorf("filters = (%q, %q), want (1080P, 合集)", got.IncludeFilter, got.ExcludeFilter)
			}
			if len(got.EpisodeMetadata) != 1 || got.EpisodeMetadata[0].Title != tt.src.meta.Title {
				t.Errorf("EpisodeMetadata = %+v, want [%+v]", got.EpisodeMetadata, *tt.src.meta)
			}
		})
	}
}
