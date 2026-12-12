package rss_test

import (
	"context"
	_ "embed"
	"errors"
	"reflect"
	"testing"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/rss"
)

//go:embed testdata/rss_3391_583.xml
var rss3391583XML []byte

//go:embed testdata/mikan_bangumi_4059_370.xml
var mikanBangumi4059XML []byte

//go:embed testdata/mikan_classic.xml
var mikanClassicXML []byte

//go:embed testdata/mikan_search.xml
var mikanSearchXML []byte

//go:embed testdata/mikan_proxy_3984_615.xml
var mikanProxy3984XML []byte

//go:embed testdata/anibt_subscriptions.xml
var anibtSubscriptionsXML []byte

//go:embed testdata/anibt_anime_622288_sakurato.xml
var anibtAnime622288XML []byte

//go:embed testdata/anibt_group_ani.xml
var anibtGroupAniXML []byte

//go:embed testdata/anibt_magnets.xml
var anibtMagnetsXML []byte

//go:embed testdata/nyaa.xml
var nyaaXML []byte

type fakeGetter struct {
	data    []byte
	err     error
	lastURL string
}

func (g *fakeGetter) Get(_ context.Context, url string) ([]byte, error) {
	g.lastURL = url
	return g.data, g.err
}

func TestParse_RealFixtures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		url            string
		data           []byte
		wantSource     rss.Source
		wantScope      rss.Scope
		wantAggregate  bool
		wantTitle      string
		wantLink       string
		wantCount      int
		wantFirstTitle string
		wantFirstURL   string
		wantFirstMikan *rss.MikanItem
		wantFirstAniBT *rss.AniBTItem
	}{
		{
			name:           "Mikan 单番单组 3391",
			url:            "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=583",
			data:           rss3391583XML,
			wantSource:     rss.SourceMikan,
			wantScope:      rss.ScopeBangumiSubgroup,
			wantAggregate:  false,
			wantTitle:      "Mikan Project - 败犬女主太多了！",
			wantLink:       "http://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=583",
			wantCount:      12,
			wantFirstTitle: "[ANi] Make Heroine ga Oosugiru /  败北女角太多了！ - 12 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			wantFirstURL:   "https://mikanani.me/Download/20240929/33fbab8f53fe4bad12f07afa5abdb7c4afa5956c.torrent",
			wantFirstMikan: &rss.MikanItem{
				Homepage: "https://mikanani.me/Home/Episode/33fbab8f53fe4bad12f07afa5abdb7c4afa5956c",
			},
		},
		{
			name:           "Mikan 单番单组 4059",
			url:            "https://mikanani.me/RSS/Bangumi?bangumiId=4059&subgroupid=370",
			data:           mikanBangumi4059XML,
			wantSource:     rss.SourceMikan,
			wantScope:      rss.ScopeBangumiSubgroup,
			wantAggregate:  false,
			wantTitle:      "Mikan Project - FX战士久留美",
			wantLink:       "http://mikanani.me/RSS/Bangumi?bangumiId=4059&subgroupid=370",
			wantCount:      10,
			wantFirstTitle: "[LoliHouse] FX战士久留美 / FX Senshi Kurumi-chan - 09 [WebRip 1080p HEVC-10bit AAC][简繁内封字幕]",
			wantFirstURL:   "https://mikanani.me/Download/20261127/860e7c005661b77785f1f1ad70deef96f3f9c383.torrent",
			wantFirstMikan: &rss.MikanItem{
				Homepage: "https://mikanani.me/Home/Episode/860e7c005661b77785f1f1ad70deef96f3f9c383",
			},
		},
		{
			name:           "Mikan 多番多组 Classic",
			url:            "https://mikanani.me/RSS/Classic",
			data:           mikanClassicXML,
			wantSource:     rss.SourceMikan,
			wantScope:      rss.ScopeMulti,
			wantAggregate:  true,
			wantTitle:      "Mikan Project - 列表模式",
			wantLink:       "http://mikanani.me/RSS/Classic",
			wantCount:      100,
			wantFirstTitle: "[云光字幕组] 学生会也有洞！ Seitokai ni mo Ana wa Aru! [08][简体双语][1080p]招募翻译",
			wantFirstURL:   "https://mikanani.me/Download/20261203/07d385c0c62528212dd10fe3fcf3604049d6fae7.torrent",
			wantFirstMikan: &rss.MikanItem{
				Homepage: "https://mikanani.me/Home/Episode/07d385c0c62528212dd10fe3fcf3604049d6fae7",
			},
		},
		{
			name:           "Mikan 多番多组 Search",
			url:            "https://mikanani.me/RSS/Search?searchstr=LoliHouse",
			data:           mikanSearchXML,
			wantSource:     rss.SourceMikan,
			wantScope:      rss.ScopeMulti,
			wantAggregate:  true,
			wantTitle:      "Mikan Project - 搜索结果:LoliHouse",
			wantLink:       "http://mikanani.me/RSS/Search?searchstr=LoliHouse",
			wantCount:      100,
			wantFirstTitle: "[LoliHouse] 侦探已经，死了。 第二季 / Tantei wa Mou, Shindeiru. S2 - 09 [WebRip 1080p HEVC-10bit AAC][简繁内封字幕]",
			wantFirstURL:   "https://mikanani.me/Download/20261203/359b66d2fae310c0e6cfda53e8589d40fc5fba07.torrent",
			wantFirstMikan: &rss.MikanItem{
				Homepage: "https://mikanani.me/Home/Episode/359b66d2fae310c0e6cfda53e8589d40fc5fba07",
			},
		},
		{
			name:           "Mikan 反代单番单组 3984",
			url:            "https://mikanani.kas.pub/RSS/Bangumi?bangumiId=3984&subgroupid=615",
			data:           mikanProxy3984XML,
			wantSource:     rss.SourceMikan,
			wantScope:      rss.ScopeBangumiSubgroup,
			wantAggregate:  false,
			wantTitle:      "Mikan Project - 遭到流放的转生重骑士凭借游戏知识大开无双",
			wantLink:       "https://mikanani.kas.pub/RSS/Bangumi?bangumiId=3984&subgroupid=615",
			wantCount:      88,
			wantFirstTitle: "[黒ネズミたち] 遭到流放的转生重骑士凭借游戏知识大开无双 / Jukishi - 22 (ABEMA 1920x1080 AVC AAC MKV)",
			wantFirstURL:   "https://mikanani.kas.pub/Download/20261129/eb820d992ecbdd48d6e85412bee1ff3d352ad55b.torrent",
			wantFirstMikan: &rss.MikanItem{
				Homepage: "https://mikanani.kas.pub/Home/Episode/eb820d992ecbdd48d6e85412bee1ff3d352ad55b",
			},
		},
		{
			name:           "AniBT 个人订阅 subscriptions（无 <anibt:*> 扩展标签）",
			url:            "https://anibt.net/rss/subscriptions.xml?key=rss_test",
			data:           anibtSubscriptionsXML,
			wantSource:     rss.SourceAniBT,
			wantScope:      rss.ScopeMulti,
			wantAggregate:  true,
			wantTitle:      "AniBT Subscriptions",
			wantLink:       "https://anibt.net/subscriptions",
			wantCount:      27,
			wantFirstTitle: "[ANi] Sasaki to Pchan / 佐佐木與文鳥小嗶 Season 2 - 09 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			wantFirstURL:   "https://anibt.net/api/torrent/rel_j7fwUyiolk0p.torrent",
		},
		{
			name:           "AniBT 单番单组 anime",
			url:            "https://anibt.net/rss/anime.xml?bgmId=622288&groupSlug=sakurato",
			data:           anibtAnime622288XML,
			wantSource:     rss.SourceAniBT,
			wantScope:      rss.ScopeBangumiSubgroup,
			wantAggregate:  false,
			wantTitle:      "桜都字幕组 · FX战士久留美",
			wantLink:       "https://anibt.net/group/sakurato",
			wantCount:      27,
			wantFirstTitle: "[桜都字幕组] FX战士久留美 / FX Senshi Kurumi-chan [09][1080P][简体内嵌]",
			wantFirstURL:   "https://anibt.net/api/torrent/rel_dQn9LU-p212q.torrent",
			wantFirstAniBT: &rss.AniBTItem{
				Type:              "anime",
				ReleaseID:         "rel_dQn9LU-p212q",
				ReleasePageURL:    "https://anibt.net/release/rel_dQn9LU-p212q",
				BgmID:             "622288",
				AnimeTitle:        "FX战士久留美",
				AnimeTitleEnglish: "FX Fighter Kurumi-chan",
				Episode:           "9",
				EpisodeKey:        "9",
				Version:           "v1",
				GroupName:         "桜都字幕组",
				GroupSlug:         "sakurato",
				Resolution:        "1080p",
				Languages:         []string{"CHS"},
				Subtitle:          "EMBEDDED",
				Format:            "MP4",
				FileSize:          318744637,
				CustomTags:        []string{"AVC", "8bit", "AAC"},
			},
		},
		{
			name:           "AniBT 多番单组 group",
			url:            "https://anibt.net/rss/group/ani.xml",
			data:           anibtGroupAniXML,
			wantSource:     rss.SourceAniBT,
			wantScope:      rss.ScopeSubgroup,
			wantAggregate:  true,
			wantTitle:      "ANi · AniBT",
			wantLink:       "https://anibt.net/group/ani",
			wantCount:      100,
			wantFirstTitle: "[ANi] 重生者的魔法一定要特別 第二季 - 21 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			wantFirstURL:   "https://anibt.net/api/torrent/rel_QyrGSdm2rzW9.torrent",
			wantFirstAniBT: &rss.AniBTItem{
				Type:           "anime",
				ReleaseID:      "rel_QyrGSdm2rzW9",
				ReleasePageURL: "https://anibt.net/release/rel_QyrGSdm2rzW9",
				BgmID:          "471844",
				AnimeTitle:     "归还者的魔法要特别 第二季",
				Episode:        "21",
				EpisodeKey:     "21",
				Version:        "v1",
				GroupName:      "ANi",
				GroupSlug:      "ani",
				Resolution:     "1080p",
				Languages:      []string{"CHT"},
				Subtitle:       "EMBEDDED",
				Format:         "MP4",
				FileSize:       364857111,
				CustomTags:     []string{"AVC", "WEB-DL", "AAC", "Baha"},
			},
		},
		{
			name:           "AniBT 多番多组 magnets（含多语言标签）",
			url:            "https://anibt.net/rss/magnets.xml",
			data:           anibtMagnetsXML,
			wantSource:     rss.SourceAniBT,
			wantScope:      rss.ScopeMulti,
			wantAggregate:  true,
			wantTitle:      "AniBT Anime Releases",
			wantLink:       "https://anibt.net/magnets",
			wantCount:      100,
			wantFirstTitle: "[绿茶字幕组] 魔法少女育成计划 restart / Mahou Shoujo Ikusei Keikaku Restart [09][WebRip][1080p][简日内嵌]",
			wantFirstURL:   "https://anibt.net/api/torrent/rel_57ES1qg6Z34l.torrent",
			wantFirstAniBT: &rss.AniBTItem{
				Type:              "anime",
				ReleaseID:         "rel_57ES1qg6Z34l",
				ReleasePageURL:    "https://anibt.net/release/rel_57ES1qg6Z34l",
				BgmID:             "418229",
				AnimeTitle:        "魔法少女育成计划 restart",
				AnimeTitleEnglish: "Magical Girl Raising Project: Restart",
				Episode:           "9",
				EpisodeKey:        "9",
				Version:           "v1",
				GroupName:         "绿茶字幕组",
				GroupSlug:         "studio-greentea",
				Resolution:        "1080p",
				Languages:         []string{"CHS", "JP"},
				Subtitle:          "EMBEDDED",
				Format:            "MP4",
				FileSize:          301804157,
				CustomTags:        []string{"WEBRip", "HEVC", "10bit", "AAC"},
			},
		},
		{
			name:           "通用站点 Nyaa 按标准 RSS 解析（无站点扩展信息）",
			url:            "https://cn.nyaa.net/?page=rss",
			data:           nyaaXML,
			wantSource:     rss.SourceUnknown,
			wantScope:      rss.ScopeUnknown,
			wantAggregate:  true,
			wantTitle:      "Nyaa - Home - Torrent File RSS",
			wantLink:       "https://nyaa.net/",
			wantCount:      75,
			wantFirstTitle: "ラブライブ！蓮ノ空女学院スクールアイドルクラブ Link Live Dream ～おいでよ！石川大観光Ⅱ～ [WEBRip] [1080p]",
			wantFirstURL:   "https://nyaa.net/download/2193000.torrent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			feed, err := rss.Parse(tc.data, tc.url)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if feed.Source != tc.wantSource {
				t.Errorf("Feed.Source = %q, want %q", feed.Source, tc.wantSource)
			}
			if feed.Scope != tc.wantScope {
				t.Errorf("Feed.Scope = %q, want %q", feed.Scope, tc.wantScope)
			}
			if feed.Scope.IsAggregate() != tc.wantAggregate {
				t.Errorf("Feed.Scope.IsAggregate() = %v, want %v", feed.Scope.IsAggregate(), tc.wantAggregate)
			}
			if feed.Title != tc.wantTitle {
				t.Errorf("Feed.Title = %q, want %q", feed.Title, tc.wantTitle)
			}
			if feed.Link != tc.wantLink {
				t.Errorf("Feed.Link = %q, want %q", feed.Link, tc.wantLink)
			}
			if len(feed.Items) != tc.wantCount {
				t.Fatalf("len(Feed.Items) = %d, want %d", len(feed.Items), tc.wantCount)
			}

			first := feed.Items[0]
			if first.Title != tc.wantFirstTitle {
				t.Errorf("first.Title = %q, want %q", first.Title, tc.wantFirstTitle)
			}
			if first.TorrentURL != tc.wantFirstURL {
				t.Errorf("first.TorrentURL = %q, want %q", first.TorrentURL, tc.wantFirstURL)
			}
			if !reflect.DeepEqual(first.Mikan, tc.wantFirstMikan) {
				t.Errorf("first.Mikan = %+v, want %+v", first.Mikan, tc.wantFirstMikan)
			}
			if !reflect.DeepEqual(first.AniBT, tc.wantFirstAniBT) {
				t.Errorf("first.AniBT = %+v, want %+v", first.AniBT, tc.wantFirstAniBT)
			}
		})
	}

	t.Run("Mikan Classic 实测零宽空格清理", func(t *testing.T) {
		t.Parallel()
		feed, err := rss.Parse(mikanClassicXML, "https://mikanani.me/RSS/Classic")
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		// 原始 XML 第 2 条以 U+200B 开头：\u200b[DPGRAW]...
		const want = "[DPGRAW][假面骑士Zeztz 告别的任务 未公开影像收录版][BDrip][1080P][×265_FLAC][MKV]"
		if got := feed.Items[1].Title; got != want {
			t.Errorf("Items[1].Title = %q, want %q", got, want)
		}
	})
}

func TestParse_Cases(t *testing.T) {
	t.Parallel()

	t.Run("空 Mikan RSS 频道合法返回空切片且识别为 Mikan", func(t *testing.T) {
		t.Parallel()
		const emptyRSS = `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Mikan Project - 搜索结果</title>
    <link>https://mikanani.me/RSS/Search?searchstr=ANININI</link>
  </channel>
</rss>`
		feed, err := rss.Parse([]byte(emptyRSS), "https://mikanani.me/RSS/Search?searchstr=ANININI")
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if feed.Source != rss.SourceMikan {
			t.Errorf("Feed.Source = %q, want %q", feed.Source, rss.SourceMikan)
		}
		if feed.Scope != rss.ScopeMulti {
			t.Errorf("Feed.Scope = %q, want %q", feed.Scope, rss.ScopeMulti)
		}
		if !feed.Scope.IsAggregate() {
			t.Errorf("Feed.Scope.IsAggregate() = false, want true")
		}
		if feed.Title != "Mikan Project - 搜索结果" {
			t.Errorf("Feed.Title = %q", feed.Title)
		}
		if len(feed.Items) != 0 {
			t.Errorf("len(Feed.Items) = %d, want 0", len(feed.Items))
		}
	})

	t.Run("空 AniBT RSS 频道合法返回空切片且识别为 AniBT（含反代场景）", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			url       string
			body      string
			wantScope rss.Scope
		}{
			{
				name: "空单集反代",
				url:  "https://proxy.example.com/rss/anime.xml?bgmId=622288&groupSlug=sakurato",
				body: `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom" xmlns:anibt="https://proxy.example.com/xmlns/rss/1.0/">
  <channel>
    <title>桜都字幕组 · 新番</title>
    <link>https://proxy.example.com/group/sakurato</link>
    <description>AniBT RSS feed for bgmId 622288 from sakurato</description>
  </channel>
</rss>`,
				wantScope: rss.ScopeBangumiSubgroup,
			},
			{
				name: "空订阅合集反代",
				url:  "https://proxy.example.com/rss/subscriptions.xml?key=rss_test",
				body: `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">
  <channel>
    <title>AniBT Subscriptions</title>
    <link>https://proxy.example.com/subscriptions</link>
  </channel>
</rss>`,
				wantScope: rss.ScopeMulti,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				feed, err := rss.Parse([]byte(tc.body), tc.url)
				if err != nil {
					t.Fatalf("Parse() error = %v", err)
				}
				if feed.Source != rss.SourceAniBT {
					t.Errorf("Feed.Source = %q, want %q", feed.Source, rss.SourceAniBT)
				}
				if feed.Scope != tc.wantScope {
					t.Errorf("Feed.Scope = %q, want %q", feed.Scope, tc.wantScope)
				}
				if len(feed.Items) != 0 {
					t.Errorf("len(Feed.Items) = %d, want 0", len(feed.Items))
				}
			})
		}
	})

	t.Run("空 Nyaa RSS 频道按通用 RSS 返回空切片且不覆盖标准 link", func(t *testing.T) {
		t.Parallel()
		const emptyNyaa = `<rss xmlns:atom="http://www.w3.org/2005/Atom" xmlns:nyaa="https://nyaa.si/xmlns/nyaa" version="2.0">
  <channel>
    <title>Nyaa - Search - Torrent File RSS</title>
    <link>https://nyaa.si/</link>
    <atom:link href="https://nyaa.si/?page=rss&amp;q=nothing" rel="self" type="application/rss+xml" />
  </channel>
</rss>`
		feed, err := rss.Parse([]byte(emptyNyaa), "")
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if feed.Source != rss.SourceUnknown {
			t.Errorf("Feed.Source = %q, want %q", feed.Source, rss.SourceUnknown)
		}
		if feed.Scope != rss.ScopeUnknown {
			t.Errorf("Feed.Scope = %q, want %q", feed.Scope, rss.ScopeUnknown)
		}
		if feed.Link != "https://nyaa.si/" {
			t.Errorf("Feed.Link = %q, want %q", feed.Link, "https://nyaa.si/")
		}
		if len(feed.Items) != 0 {
			t.Errorf("len(Feed.Items) = %d, want 0", len(feed.Items))
		}
	})

	t.Run("无 enclosure 取 link，空链接条目跳过，标题规范化（含零宽字符与 BOM），未知站点无站点扩展字段", func(t *testing.T) {
		t.Parallel()
		const xmlDoc = "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n" +
			"<rss version=\"2.0\">\n" +
			"  <channel>\n" +
			"    <title>  Test Feed  </title>\n" +
			"    <item>\n" +
			"      <title>  \ufeff\u200b【字幕组】番剧名称\r\n - 01 【1080P】\u200b  </title>\n" +
			"      <link>  https://example.org/download/12345.torrent  </link>\n" +
			"    </item>\n" +
			"    <item>\n" +
			"      <title>缺少链接的坏条目</title>\n" +
			"      <link>   </link>\n" +
			"    </item>\n" +
			"  </channel>\n" +
			"</rss>"
		feed, err := rss.Parse([]byte(xmlDoc), "")
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if feed.Source != rss.SourceUnknown {
			t.Errorf("Feed.Source = %q, want %q", feed.Source, rss.SourceUnknown)
		}
		if feed.Scope != rss.ScopeUnknown {
			t.Errorf("Feed.Scope = %q, want %q", feed.Scope, rss.ScopeUnknown)
		}
		if !feed.Scope.IsAggregate() {
			t.Errorf("Feed.Scope.IsAggregate() = false, want true")
		}
		if feed.Title != "Test Feed" {
			t.Errorf("Feed.Title = %q, want %q", feed.Title, "Test Feed")
		}
		if len(feed.Items) != 1 {
			t.Fatalf("len(Feed.Items) = %d, want 1", len(feed.Items))
		}
		got := feed.Items[0]
		if want := "[字幕组]番剧名称 - 01 [1080P]"; got.Title != want {
			t.Errorf("Item.Title = %q, want %q", got.Title, want)
		}
		if want := "https://example.org/download/12345.torrent"; got.TorrentURL != want {
			t.Errorf("Item.TorrentURL = %q, want %q", got.TorrentURL, want)
		}
		if got.Mikan != nil {
			t.Errorf("Item.Mikan = %+v, want nil", got.Mikan)
		}
		if got.AniBT != nil {
			t.Errorf("Item.AniBT = %+v, want nil", got.AniBT)
		}
	})

	invalidCases := []struct {
		name string
		body string
	}{
		{name: "空内容", body: ""},
		{name: "HTML 错误页", body: "<html><body>502 Bad Gateway</body></html>"},
		{name: "非 RSS XML", body: "<error>rate limited</error>"},
		{name: "缺少 channel 节点", body: `<rss version="2.0"></rss>`},
		{name: "损坏的 XML", body: "<rss><channel><title>broken"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := rss.Parse([]byte(tc.body), ""); err == nil {
				t.Fatalf("Parse(%s) expected error, got nil", tc.name)
			}
		})
	}
}

func TestClient_Fetch(t *testing.T) {
	t.Parallel()

	const rssURL = "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=583"

	t.Run("正常拉取并解析", func(t *testing.T) {
		t.Parallel()
		getter := &fakeGetter{data: rss3391583XML}
		client := rss.NewClient(getter)

		feed, err := client.Fetch(context.Background(), "  "+rssURL+"  ")
		if err != nil {
			t.Fatalf("Fetch() error = %v", err)
		}
		if getter.lastURL != rssURL {
			t.Errorf("getter requested URL = %q, want %q", getter.lastURL, rssURL)
		}
		if feed.Source != rss.SourceMikan {
			t.Errorf("Feed.Source = %q, want %q", feed.Source, rss.SourceMikan)
		}
		if feed.Scope != rss.ScopeBangumiSubgroup {
			t.Errorf("Feed.Scope = %q, want %q", feed.Scope, rss.ScopeBangumiSubgroup)
		}
		if feed.Scope.IsAggregate() {
			t.Errorf("Feed.Scope.IsAggregate() = true, want false")
		}
		if feed.Title != "Mikan Project - 败犬女主太多了！" {
			t.Errorf("Feed.Title = %q", feed.Title)
		}
		if len(feed.Items) != 12 {
			t.Errorf("len(Feed.Items) = %d, want 12", len(feed.Items))
		}
	})

	t.Run("透传网络暂时性错误标签", func(t *testing.T) {
		t.Parallel()
		transientErr := apperrors.New(apperrors.ErrTransient, "upstream timeout")
		client := rss.NewClient(&fakeGetter{err: transientErr})

		_, err := client.Fetch(context.Background(), rssURL)
		if !errors.Is(err, apperrors.ErrTransient) {
			t.Fatalf("Fetch() error = %v, want ErrTransient", err)
		}
	})

	t.Run("原样透传 context.Canceled", func(t *testing.T) {
		t.Parallel()
		client := rss.NewClient(&fakeGetter{err: context.Canceled})

		_, err := client.Fetch(context.Background(), rssURL)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Fetch() error = %v, want context.Canceled", err)
		}
		if apperrors.IsRetryable(err) {
			t.Fatalf("context.Canceled should not be retryable")
		}
	})

	t.Run("空 URL 返回错误", func(t *testing.T) {
		t.Parallel()
		client := rss.NewClient(&fakeGetter{data: rss3391583XML})
		if _, err := client.Fetch(context.Background(), "   "); err == nil {
			t.Fatal("empty URL Fetch() expected error, got nil")
		}
	})
}

func TestClient_Fetch_Scope(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		url           string
		data          []byte
		wantSource    rss.Source
		wantScope     rss.Scope
		wantAggregate bool
	}{
		// Mikan 四象限划分（含反代）
		{
			name:          "Mikan 单番单组（bangumiId + subgroupid，非聚合）",
			url:           "https://mikanani.me/RSS/Bangumi?bangumiId=4059&subgroupid=370",
			data:          mikanBangumi4059XML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:          "Mikan 反代单番单组（非聚合）",
			url:           "https://mikanani.kas.pub/RSS/Bangumi?bangumiId=3984&subgroupid=615",
			data:          mikanProxy3984XML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:          "Mikan 单番多组（仅 bangumiId，聚合）",
			url:           "https://mikanani.me/RSS/Bangumi?bangumiId=4059",
			data:          mikanBangumi4059XML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeBangumi,
			wantAggregate: true,
		},
		{
			name:          "Mikan 无 bangumiId 的 Bangumi 链接归为 Unknown",
			url:           "https://mikanani.me/RSS/Bangumi?subgroupid=370",
			data:          mikanBangumi4059XML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeUnknown,
			wantAggregate: true,
		},
		{
			name:          "Mikan 全站 Classic（多番多组，聚合）",
			url:           "https://mikanani.me/RSS/Classic",
			data:          mikanClassicXML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},
		{
			name:          "Mikan 搜索 Search（多番多组，聚合）",
			url:           "https://mikanani.me/RSS/Search?searchstr=LoliHouse",
			data:          mikanSearchXML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},
		{
			name:          "Mikan 个人订阅 MyBangumi（多番多组，聚合）",
			url:           "https://mikanani.me/RSS/MyBangumi?token=abc",
			data:          mikanClassicXML,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},

		// AniBT 四象限划分（含兼容参数与反代）
		{
			name:          "AniBT 单番单组（bgmId + groupSlug，非聚合）",
			url:           "https://anibt.net/rss/anime.xml?bgmId=622288&groupSlug=sakurato",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:          "AniBT 单番单组（兼容 bangumiId + subgroupid，非聚合）",
			url:           "https://proxy.example.com/rss/anime.xml?bangumiId=622288&subgroupid=370",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:          "AniBT 单番多组（仅 bangumiId，聚合）",
			url:           "https://proxy.example.com/rss/anime.xml?bangumiId=622288",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeBangumi,
			wantAggregate: true,
		},
		{
			name:          "AniBT 多番单组（仅 groupSlug，聚合）",
			url:           "https://anibt.net/rss/anime.xml?groupSlug=sakurato",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeSubgroup,
			wantAggregate: true,
		},
		{
			name:          "AniBT 多番单组（仅 subgroupid，聚合）",
			url:           "https://anibt.net/rss/anime.xml?subgroupid=370",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeSubgroup,
			wantAggregate: true,
		},
		{
			name:          "AniBT 字幕组短链（多番单组，聚合）",
			url:           "https://anibt.net/rss/group/ani.xml",
			data:          anibtGroupAniXML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeSubgroup,
			wantAggregate: true,
		},
		{
			name:          "AniBT 全站磁力 RSS（无 q，多番多组聚合）",
			url:           "https://anibt.net/rss/magnets.xml",
			data:          anibtMagnetsXML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},
		{
			name:          "AniBT 全站磁力 RSS（带 q，多番多组聚合）",
			url:           "https://anibt.net/rss/magnets.xml?q=sakurato&episode=9",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},
		{
			name:          "AniBT 个人订阅 RSS（反代，多番多组聚合）",
			url:           "https://proxy.example.com/rss/subscriptions.xml?key=rss_test",
			data:          anibtSubscriptionsXML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeMulti,
			wantAggregate: true,
		},
		{
			name:          "AniBT 其他类 RSS 暂归为 Unknown",
			url:           "https://anibt.net/rss/other/music.xml",
			data:          anibtAnime622288XML,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeUnknown,
			wantAggregate: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := rss.NewClient(&fakeGetter{data: tc.data})
			feed, err := client.Fetch(context.Background(), tc.url)
			if err != nil {
				t.Fatalf("Fetch() error = %v", err)
			}
			if feed.Source != tc.wantSource {
				t.Errorf("Feed.Source = %q, want %q", feed.Source, tc.wantSource)
			}
			if feed.Scope != tc.wantScope {
				t.Errorf("Feed.Scope = %q, want %q", feed.Scope, tc.wantScope)
			}
			if feed.Scope.IsAggregate() != tc.wantAggregate {
				t.Errorf("Feed.Scope.IsAggregate() = %v, want %v", feed.Scope.IsAggregate(), tc.wantAggregate)
			}
		})
	}
}

func BenchmarkParse(b *testing.B) {
	cases := []struct {
		name string
		url  string
		data []byte
	}{
		{name: "MikanClassic", url: "https://mikanani.me/RSS/Classic", data: mikanClassicXML},
		{name: "AniBTGroupAni", url: "https://anibt.net/rss/group/ani.xml", data: anibtGroupAniXML},
		{name: "AniBTMagnets", url: "https://anibt.net/rss/magnets.xml", data: anibtMagnetsXML},
		{name: "NyaaHome", url: "https://cn.nyaa.net/?page=rss", data: nyaaXML},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.data)))
			b.ResetTimer()
			for b.Loop() {
				if _, err := rss.Parse(tc.data, tc.url); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
