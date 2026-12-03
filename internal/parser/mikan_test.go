package parser

import (
	"context"
	_ "embed"
	"errors"
	"testing"

	"goto-bangumi/internal/apperrors"
)

//go:embed testdata/mikan_3599.html
var mikan3599HTML []byte

//go:embed testdata/mikan_3751.html
var mikan3751HTML []byte

//go:embed testdata/mikan_3790.html
var mikan3790HTML []byte

//go:embed testdata/mikan_edge_case.html
var mikanEdgeCaseHTML []byte

func TestMikanParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		homepage    string
		html        []byte
		wantMikanID int
		wantTitle   string
		wantSeason  int
		wantPoster  string
	}{
		{
			name:        "拥有超常技能的异世界流浪美食家 第二季",
			homepage:    "https://mikanani.me/Home/Episode/8c94c1699735481c8b2b18dba38908042f53adcc",
			html:        mikan3751HTML,
			wantMikanID: 3751,
			wantTitle:   "拥有超常技能的异世界流浪美食家",
			wantSeason:  2,
			wantPoster:  "https://mikanani.me/images/Bangumi/202510/0710007f.jpg",
		},
		{
			name:        "妖怪旅馆营业中",
			homepage:    "https://mikanani.me/Home/Episode/f2340bae48a4c7eae1421190d603d4c889d490b7",
			html:        mikan3790HTML,
			wantMikanID: 3790,
			wantTitle:   "妖怪旅馆营业中",
			wantSeason:  2,
			wantPoster:  "https://mikanani.me/images/Bangumi/202510/0d10efc3.jpg",
		},
		{
			name:        "夏日口袋",
			homepage:    "https://mikanani.me/Home/Episode/8c2e3e9f7b71419a513d2647f5004f3a0f08a7f0",
			html:        mikan3599HTML,
			wantMikanID: 3599,
			wantTitle:   "夏日口袋",
			wantSeason:  1,
			wantPoster:  "https://mikanani.me/images/Bangumi/202504/076c1094.jpg",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestParser(t, map[string][]byte{
				tt.homepage: tt.html,
			}, nil)

			mikanInfo, err := p.ParseMikan(context.Background(), tt.homepage)
			if err != nil {
				t.Fatalf("ParseMikan(%q) error = %v", tt.homepage, err)
			}
			if mikanInfo == nil {
				t.Fatalf("ParseMikan(%q) returned nil", tt.homepage)
			}
			if mikanInfo.ID != tt.wantMikanID {
				t.Errorf("MikanID = %d, want %d", mikanInfo.ID, tt.wantMikanID)
			}
			if mikanInfo.OfficialTitle != tt.wantTitle {
				t.Errorf("OfficialTitle = %q, want %q", mikanInfo.OfficialTitle, tt.wantTitle)
			}
			if mikanInfo.Season != tt.wantSeason {
				t.Errorf("Season = %d, want %d", mikanInfo.Season, tt.wantSeason)
			}
			if mikanInfo.PosterLink != tt.wantPoster {
				t.Errorf("PosterLink = %q, want %q", mikanInfo.PosterLink, tt.wantPoster)
			}
		})
	}
}

func TestMikanPoster(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		homepage   string
		html       []byte
		wantPoster string
	}{
		{
			name:       "拥有超常技能的异世界流浪美食家 第二季",
			homepage:   "https://mikanani.me/Home/Episode/8c94c1699735481c8b2b18dba38908042f53adcc",
			html:       mikan3751HTML,
			wantPoster: "https://mikanani.me/images/Bangumi/202510/0710007f.jpg",
		},
		{
			name:       "夏日口袋",
			homepage:   "https://mikanani.me/Home/Episode/8c2e3e9f7b71419a513d2647f5004f3a0f08a7f0",
			html:       mikan3599HTML,
			wantPoster: "https://mikanani.me/images/Bangumi/202504/076c1094.jpg",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestParser(t, map[string][]byte{
				tt.homepage: tt.html,
			}, nil)

			posterLink, err := p.ParseMikanPoster(context.Background(), tt.homepage)
			if err != nil {
				t.Fatalf("ParseMikanPoster(%q) error = %v", tt.homepage, err)
			}
			if posterLink != tt.wantPoster {
				t.Errorf("PosterLink = %q, want %q", posterLink, tt.wantPoster)
			}
		})
	}
}

// TestMikanParseEdgeCase 测试真实抓包中的边缘页面：未关联番剧（无 RSS 链接）、默认图片与 404
func TestMikanParseEdgeCase(t *testing.T) {
	t.Parallel()
	const edgeHomepage = "https://mikanani.me/Home/Episode/699000310671bae565c37abb20d119824efeb6f0"

	t.Run("没有RSS链接（无法获取mikanID）", func(t *testing.T) {
		t.Parallel()
		p := newTestParser(t, map[string][]byte{
			edgeHomepage: mikanEdgeCaseHTML,
		}, nil)

		mikanInfo, err := p.ParseMikan(context.Background(), edgeHomepage)
		// 应该返回错误，因为页面没有RSS链接
		if err == nil {
			t.Fatalf("ParseMikan(%q) expected error, got nil", edgeHomepage)
		}
		// 验证解析失败不可重试（调用方应降级到 TMDB，而不是当作网络错误跳过）
		if apperrors.IsRetryable(err) {
			t.Errorf("ParseMikan(%q) expected non-retryable error, got %v", edgeHomepage, err)
		}
		if mikanInfo != nil {
			t.Errorf("ParseMikan(%q) expected nil, got %+v", edgeHomepage, mikanInfo)
		}
	})

	// mikan 是有默认图片的，所以不会报错
	t.Run("没有poster链接时使用默认图片", func(t *testing.T) {
		t.Parallel()
		p := newTestParser(t, map[string][]byte{
			edgeHomepage: mikanEdgeCaseHTML,
		}, nil)

		posterLink, err := p.ParseMikanPoster(context.Background(), edgeHomepage)
		if err != nil {
			t.Fatalf("ParseMikanPoster(%q) error = %v", edgeHomepage, err)
		}
		// 验证是否返回了默认图片链接
		if posterLink == "" {
			t.Errorf("ParseMikanPoster(%q) expected default image link, got empty string", edgeHomepage)
		}
	})

	t.Run("页面404返回ErrNotFound", func(t *testing.T) {
		t.Parallel()
		p := newTestParser(t, nil, nil)

		homepage := "https://mikanani.me/Home/Episode/0000000000000000000000000000000000000000"
		_, err := p.ParseMikan(context.Background(), homepage)
		if !errors.Is(err, apperrors.ErrNotFound) {
			t.Fatalf("ParseMikan(%q) err = %v, want ErrNotFound", homepage, err)
		}
		if apperrors.IsRetryable(err) {
			t.Errorf("ParseMikan(%q) 404 should not be retryable", homepage)
		}
	})
}
