package parser

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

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
		include  string
		exclude  string
		expected bool
	}{
		{
			name: "exclude false",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 1080p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			exclude:  "1080p,meow",
			expected: false,
		},
		{
			name: "exclude true",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 720p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			exclude:  "1080p,meow",
			expected: true,
		},
		{
			name: "include true",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 1080p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			include:  "1080p,meow",
			expected: true,
		},
		{
			name: "include false",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 720p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			include:  "1080p,meow",
			expected: false,
		},
		{
			name: "include empty",
			torrent: model.Torrent{
				Name: "[喵萌奶茶屋&LoliHouse] 败犬女主角也太多了！ / 败犬女主太多了！ / 负けヒロインが多すぎる！ / Make Heroine ga Oosugiru! [01-12合集][WebRip 1080p HEVC-10bit AAC][简繁日内封字幕][Fin]",
			},
			expected: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := FilterTorrent(&tt.torrent, tt.include, tt.exclude)
			if result != tt.expected {
				t.Errorf("FilterTorrent() = %v, want %v, torrent name %s", result, tt.expected, tt.torrent.Name)
			}
		})
	}
}

func TestAnalyse(t *testing.T) {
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

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Homepage: chitoseHomepage,
	})
	if err != nil {
		t.Fatalf("Analyse() error = %v, want nil", err)
	}
	if res == nil || res.Anime == nil {
		t.Fatal("Analyse() = nil, want non-nil")
	}
	got := res.Anime
	if got.Title != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("Title = %v, want 弹珠汽水瓶里的千岁同学", got.Title)
	}
	if got.Year != "2025" {
		t.Errorf("Year = %v, want 2025", got.Year)
	}
	if got.Season != 1 {
		t.Errorf("Season = %v, want 1", got.Season)
	}
	if got.TotalEpisodes != 13 {
		t.Errorf("TotalEpisodes = %d, want 13", got.TotalEpisodes)
	}
	if got.BroadcastStatus != model.BroadcastAiring {
		t.Errorf("BroadcastStatus = %q, want %q", got.BroadcastStatus, model.BroadcastAiring)
	}
	// 2025-10-07 为星期二 (time.Tuesday == 2)
	if got.Weekday != int(time.Tuesday) {
		t.Errorf("Weekday = %d, want %d (Tuesday)", got.Weekday, time.Tuesday)
	}
	if got.PosterURL != "https://mikanani.me/images/Bangumi/202510/37749647.jpg" {
		t.Errorf("PosterURL = %v, want Mikan poster", got.PosterURL)
	}
	if res.IncludeFilter != "1080P" || res.ExcludeFilter != "合集" {
		t.Errorf("filters = (%q, %q), want (1080P, 合集)", res.IncludeFilter, res.ExcludeFilter)
	}
	mikanSrc := got.SourceByProvider(model.ProviderMikan)
	if mikanSrc == nil || mikanSrc.ExternalID != "3774" || mikanSrc.Title != "弹珠汽水瓶里的千岁同学" {
		t.Errorf("mikan source = %+v, want ID 3774", mikanSrc)
	}
	tmdbSrc := got.SourceByProvider(model.ProviderTMDB)
	if tmdbSrc == nil || tmdbSrc.ExternalID != "261343" || tmdbSrc.Season != 1 {
		t.Errorf("tmdb source = %+v, want ID 261343 season 1", tmdbSrc)
	}
}

func TestAnalyse_WithAniBTBgmID(t *testing.T) {
	t.Parallel()
	p := newTestParser(t, nil, nil)

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:       "[桜都字幕组] FX战士久留美 / FX Senshi Kurumi-chan [09][1080P][简体内嵌]",
		BgmID:      "622288",
		AnimeTitle: "FX战士久留美",
		Subgroup:   "桜都字幕组",
	})
	if err != nil {
		t.Fatalf("Analyse() error = %v", err)
	}
	if res.Anime.Title != "FX战士久留美" {
		t.Errorf("Title = %q, want FX战士久留美", res.Anime.Title)
	}
	bgmSrc := res.Anime.SourceByProvider(model.ProviderBgmTV)
	if bgmSrc == nil || bgmSrc.ExternalID != "622288" {
		t.Fatalf("bgmtv source = %+v, want external_id 622288", bgmSrc)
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

func TestAnalyse_MikanNotFoundFallsBackToTMDB(t *testing.T) {
	t.Parallel()
	// Mikan 页面未登记在 fixtures 中，返回 404（ErrNotFound），应降级到 TMDB 而不是中止
	p := newTestParser(t, map[string][]byte{
		SearchURL("狼与香辛料"):   tmdbSearchWolf,
		InfoURL(229676, "zh"): tmdbInfo229676,
	}, nil)

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	})
	if err != nil {
		t.Fatalf("Analyse() error = %v, want nil", err)
	}
	if got := res.Anime.SourceByProvider(model.ProviderMikan); got != nil {
		t.Errorf("mikan source = %+v, want nil", got)
	}
	if got := res.Anime.SourceByProvider(model.ProviderTMDB); got == nil || got.ExternalID != "229676" {
		t.Errorf("tmdb source = %+v, want TMDB 229676", got)
	}
}

func TestAnalyse_AllExternalNotFoundFallsBackToMeta(t *testing.T) {
	t.Parallel()
	// Mikan 与 TMDB 均返回 404，应降级使用本地种子名解析结果
	p := newTestParser(t, nil, nil)

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:     "[ANi] 未收录测试番剧 - 01 [1080P][WEB-DL][CHT][MP4]",
		Homepage: "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000404",
	})
	if err != nil {
		t.Fatalf("Analyse() error = %v, want nil", err)
	}
	if res == nil || res.Anime == nil {
		t.Fatal("Analyse() = nil, want non-nil")
	}
	if len(res.Anime.Sources) != 0 {
		t.Errorf("expected empty Sources, got %+v", res.Anime.Sources)
	}
	if res.Anime.Title != "未收录测试番剧" {
		t.Errorf("Title = %q, want %q", res.Anime.Title, "未收录测试番剧")
	}
	if res.Anime.Season != 1 {
		t.Errorf("Season = %d, want 1", res.Anime.Season)
	}
}

func TestAnalyse_TMDBUnauthorizedAborts(t *testing.T) {
	t.Parallel()
	const chitoseHomepage = "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff"

	// Mikan 正常返回，但 TMDB 返回 401（API key 无效 -> ErrConfig），必须中止而不能静默降级
	p := newTestParserWithHandler(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == chitoseHomepage {
			return httpResponse(http.StatusOK, mikan3774Ep02HTML), nil
		}
		return httpResponse(http.StatusUnauthorized, []byte(`{"status_code":7,"status_message":"Invalid API key"}`)), nil
	}, nil)

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:     "[ANi] Chitose Is in the Ramune Bottle / 弹珠汽水瓶里的千岁同学 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Homepage: chitoseHomepage,
	})
	if !errors.Is(err, apperrors.ErrConfig) {
		t.Fatalf("Analyse() error = %v, want ErrConfig", err)
	}
	if res != nil {
		t.Errorf("Analyse() = %+v, want nil on ErrConfig abort", res)
	}
}

func TestAnalyse_MikanServerErrorAborts(t *testing.T) {
	t.Parallel()
	// Mikan 返回 500（站点暂时性故障 -> ErrTransient），应中止并等待下轮重试，避免降级入库
	p := newTestParserWithHandler(t, func(req *http.Request) (*http.Response, error) {
		return httpResponse(http.StatusInternalServerError, nil), nil
	}, nil)

	res, err := p.Analyse(context.Background(), AnalyseInput{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	})
	if err == nil || !apperrors.IsRetryable(err) {
		t.Fatalf("Analyse() error = %v, want retryable ErrTransient", err)
	}
	if res != nil {
		t.Errorf("Analyse() = %+v, want nil on transient abort", res)
	}
}

func TestAnalyse_CanceledAborts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestParser(t, nil, nil)
	res, err := p.Analyse(ctx, AnalyseInput{
		Name:     "[ANi] 狼与香辛料 - 02 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
		Homepage: "https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Analyse() error = %v, want context.Canceled", err)
	}
	if res != nil {
		t.Errorf("Analyse() = %+v, want nil on abort", res)
	}
}

func TestAnimeSources_ToAnimeResult(t *testing.T) {
	t.Parallel()
	mikanItem := &MikanInfo{
		ID:            3774,
		OfficialTitle: "弹珠汽水瓶里的千岁同学",
		Season:        1,
		PosterLink:    "https://mikanani.me/images/Bangumi/202510/37749647.jpg",
	}
	tmdbItem := &TMDBInfo{
		ID:         261343,
		Title:      "千岁同学在弹珠汽水瓶里面",
		Year:       "2025",
		Season:     2,
		PosterLink: "https://image.tmdb.org/t/p/w780/tmdb_poster.jpg",
	}

	tests := []struct {
		name       string
		src        animeSources
		wantTitle  string
		wantPoster string
		wantSeason int
		wantYear   string
	}{
		{
			name: "Mikan与TMDB均有：标题封面优先Mikan，季度年份以TMDB为准",
			src: animeSources{
				meta:  &TitleMeta{Title: "本地标题", Season: 1},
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
			src: animeSources{
				meta: &TitleMeta{Title: "本地标题", Season: 1},
				tmdb: tmdbItem,
			},
			wantTitle:  tmdbItem.Title,
			wantPoster: tmdbItem.PosterLink,
			wantSeason: tmdbItem.Season,
			wantYear:   tmdbItem.Year,
		},
		{
			name: "仅Mikan（TMDB未收录）",
			src: animeSources{
				meta:  &TitleMeta{Title: "本地标题", Season: 3},
				mikan: mikanItem,
			},
			wantTitle:  mikanItem.OfficialTitle,
			wantPoster: mikanItem.PosterLink,
			wantSeason: mikanItem.Season,
			wantYear:   "",
		},
		{
			name: "外部源均缺失，回退本地解析结果",
			src: animeSources{
				meta: &TitleMeta{Title: "本地标题", Season: 2},
			},
			wantTitle:  "本地标题",
			wantPoster: "",
			wantSeason: 2,
			wantYear:   "",
		},
		{
			name: "所有季度均为0时默认第1季",
			src: animeSources{
				meta: &TitleMeta{Title: "本地标题", Season: 0},
			},
			wantTitle:  "本地标题",
			wantPoster: "",
			wantSeason: 1,
			wantYear:   "",
		},
	}

	now := time.Now()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := tt.src.toAnimeResult(now, "1080P", "合集")
			got := res.Anime
			if got.Title != tt.wantTitle {
				t.Errorf("Title = %q, want %q", got.Title, tt.wantTitle)
			}
			if got.PosterURL != tt.wantPoster {
				t.Errorf("PosterURL = %q, want %q", got.PosterURL, tt.wantPoster)
			}
			if got.Season != tt.wantSeason {
				t.Errorf("Season = %d, want %d", got.Season, tt.wantSeason)
			}
			if got.Year != tt.wantYear {
				t.Errorf("Year = %q, want %q", got.Year, tt.wantYear)
			}
			if res.IncludeFilter != "1080P" || res.ExcludeFilter != "合集" {
				t.Errorf("filters = (%q, %q), want (1080P, 合集)", res.IncludeFilter, res.ExcludeFilter)
			}
		})
	}
}
