package parser

import (
	"context"
	_ "embed"
	"fmt"
	"testing"
)

//go:embed testdata/tmdb_search_wolf.json
var tmdbSearchWolf []byte

//go:embed testdata/tmdb_info_229676.json
var tmdbInfo229676 []byte

//go:embed testdata/tmdb_search_hyakusho.json
var tmdbSearchHyakusho []byte

//go:embed testdata/tmdb_search_hyakusho_star.json
var tmdbSearchHyakushoStar []byte

//go:embed testdata/tmdb_search_classroom.json
var tmdbSearchClassroom []byte

//go:embed testdata/tmdb_info_72517.json
var tmdbInfoClassroom72517 []byte

func TestTMDBSearch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		keyword       string
		searchData    []byte
		wantCount     int
		wantFirstID   int
		wantFirstName string
	}{
		{
			name:          "百姓贵族 - 正常搜索",
			keyword:       "百姓贵族",
			searchData:    tmdbSearchHyakusho,
			wantCount:     1,
			wantFirstID:   221165,
			wantFirstName: "Hyakusho Kizoku-the farmer's days",
		},
		{
			name:       "★百姓贵族 - 带特殊字符返回空结果",
			keyword:    "★百姓贵族",
			searchData: tmdbSearchHyakushoStar,
			wantCount:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestParser(t, map[string][]byte{
				SearchURL(tt.keyword): tt.searchData,
			}, nil)

			results, err := p.TMDBSearch(context.Background(), tt.keyword)
			if err != nil {
				t.Fatalf("TMDBSearch() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("TMDBSearch() results count = %d, want %d", len(results), tt.wantCount)
			}
			if tt.wantCount > 0 {
				if results[0].ID != tt.wantFirstID {
					t.Errorf("TMDBSearch() first result ID = %d, want %d", results[0].ID, tt.wantFirstID)
				}
				if results[0].Name != tt.wantFirstName {
					t.Errorf("TMDBSearch() first result Name = %s, want %s", results[0].Name, tt.wantFirstName)
				}
			}
			t.Logf("TMDBSearch(%s) returned %d results", tt.keyword, len(results))
		})
	}
}

func TestTmdbParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		title             string
		searchData        []byte
		infoData          []byte
		wantID            int
		wantTitle         string
		wantOriginalTitle string
		wantYear          string
		wantSeason        string
		wantPosterLink    string
	}{
		{
			name:              "狼与香辛料",
			title:             "狼与香辛料",
			searchData:        tmdbSearchWolf,
			infoData:          tmdbInfo229676,
			wantID:            229676,
			wantTitle:         "狼与香辛料 行商邂逅贤狼",
			wantOriginalTitle: "狼と香辛料 MERCHANT MEETS THE WISE WOLF",
			wantYear:          "2024",
			wantSeason:        "1",
			wantPosterLink:    "https://image.tmdb.org/t/p/w780/vgfhyqA6n8WWiDhHXdVRBMHAqQw.jpg",
		},
		{
			name:              "欢迎来到实力至上主义的教室",
			title:             "欢迎来到实力至上主义的教室",
			searchData:        tmdbSearchClassroom,
			infoData:          tmdbInfoClassroom72517,
			wantID:            72517,
			wantTitle:         "欢迎来到实力至上主义的教室",
			wantOriginalTitle: "ようこそ実力至上主義の教室へ",
			wantYear:          "2017",
			wantSeason:        "4",
			wantPosterLink:    "https://image.tmdb.org/t/p/w780/pQf2CYvrZBVFEFD1OfDMm9m4ndf.jpg",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestParser(t, map[string][]byte{
				SearchURL(tt.title):       tt.searchData,
				InfoURL(tt.wantID, "zh"): tt.infoData,
			}, nil)

			info, err := p.ParseTMDB(context.Background(), tt.title, "zh")
			if err != nil {
				t.Fatalf("ParseTMDB() error = %v", err)
			}
			if info == nil {
				t.Fatalf("ParseTMDB() returned nil for title: %s", tt.title)
			}
			if tt.wantID != 0 && info.ID != tt.wantID {
				t.Errorf("ParseTMDB() ID = %v, want %v", info.ID, tt.wantID)
			}
			if tt.wantTitle != "" && info.Title != tt.wantTitle {
				t.Errorf("ParseTMDB() Title = %v, want %v", info.Title, tt.wantTitle)
			}
			if tt.wantOriginalTitle != "" && info.OriginalTitle != tt.wantOriginalTitle {
				t.Errorf("ParseTMDB() OriginalTitle = %v, want %v", info.OriginalTitle, tt.wantOriginalTitle)
			}
			if tt.wantYear != "" && info.Year != tt.wantYear {
				t.Errorf("ParseTMDB() Year = %v, want %v", info.Year, tt.wantYear)
			}
			if tt.wantSeason != "" && fmt.Sprintf("%d", info.Season) != tt.wantSeason {
				t.Errorf("ParseTMDB() Season = %v, want %v", info.Season, tt.wantSeason)
			}
			if tt.wantPosterLink != "" && info.PosterLink != tt.wantPosterLink {
				t.Errorf("ParseTMDB() PosterLink = %v, want %v", info.PosterLink, tt.wantPosterLink)
			}
			t.Logf("ParseTMDB() returned: %+v", info)
		})
	}
}
