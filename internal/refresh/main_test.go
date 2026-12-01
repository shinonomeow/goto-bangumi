package refresh

import (
	"bytes"
	_ "embed"
	"io"
	"net/http"
	"os"
	"testing"

	"goto-bangumi/internal/network"
	"goto-bangumi/internal/parser"
)

// RSS 测试数据
//
//go:embed testdata/rss_mybangumi.xml
var rssMybangumiXML []byte

// Mikan 页面测试数据
//
//go:embed testdata/mikan_3774.html
var mikan3774HTML []byte

//go:embed testdata/mikan_3749.html
var mikan3749HTML []byte

//go:embed testdata/mikan_3676.html
var mikan3676HTML []byte

//go:embed testdata/mikan_3784.html
var mikan3784HTML []byte

//go:embed testdata/mikan_3774_ep02.html
var mikan3774Ep02HTML []byte

// TMDB 搜索测试数据
//
//go:embed testdata/tmdb_search_chitose.json
var tmdbSearchChitose []byte

//go:embed testdata/tmdb_search_koikoi.json
var tmdbSearchKoikoi []byte

//go:embed testdata/tmdb_search_tougen.json
var tmdbSearchTougen []byte

//go:embed testdata/tmdb_search_isekai.json
var tmdbSearchIsekai []byte

// TMDB 详情测试数据
//
//go:embed testdata/tmdb_info_261343.json
var tmdbInfo261343 []byte

//go:embed testdata/tmdb_info_282662.json
var tmdbInfo282662 []byte

//go:embed testdata/tmdb_info_253811.json
var tmdbInfo253811 []byte

//go:embed testdata/tmdb_info_87478.json
var tmdbInfo87478 []byte

// RefreshRSS 测试数据 - 败犬女主太多了！(bangumiId=3391, subgroupid=370)
//
//go:embed testdata/rss_bangumi_3391.xml
var rssBangumi3391XML []byte

//go:embed testdata/mikan_3391.html
var mikan3391HTML []byte

//go:embed testdata/tmdb_search_makeine.json
var tmdbSearchMakeine []byte

//go:embed testdata/tmdb_info_241535.json
var tmdbInfo241535 []byte

// TestMain 在所有测试运行前注入内存 mock Transport，替代旧的全局缓存后门
func TestMain(m *testing.M) {
	fixtures := map[string][]byte{
		// RSS 数据
		"https://mikanani.me/RSS/MyBangumi?token=test":                     rssMybangumiXML,
		"https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=370":    rssBangumi3391XML,

		// Mikan 页面数据 - FindNewBangumi 测试用
		"https://mikanani.me/Home/Episode/46a4d69be33f6923c3eab31fe70e27b42b57a643": mikan3774HTML,     // 弹珠汽水瓶里的千岁同学
		"https://mikanani.me/Home/Episode/123fc0383afd2ccd36f49da3d31f1348c2a029b7": mikan3749HTML,     // 跨越种族与你相恋
		"https://mikanani.me/Home/Episode/00e085199ec6226948d9851c7a789ce67ba94c61": mikan3749HTML,     // 跨越种族与你相恋 另一集
		"https://mikanani.me/Home/Episode/fa57b5211750399db0c02feac09f8888f4180c3d": mikan3676HTML,     // 桃源暗鬼
		"https://mikanani.me/Home/Episode/826e7bd3625020312f68d724c025b2a646ac044d": mikan3784HTML,     // 异世界四重奏
		"https://mikanani.me/Home/Episode/8104af2208a83747aab89198f66e2b1e8acfcb05": mikan3784HTML,     // 异世界四重奏 合集
		"https://mikanani.me/Home/Episode/d2de7ee4aeb90901df425b2f2b1dd67cf1ad0f5b": mikan3774HTML,     // 弹珠汽水瓶里的千岁同学 另一集
		"https://mikanani.me/Home/Episode/7c8c41e409922d9f2c34a726c92e77daf05558ff": mikan3774Ep02HTML, // 弹珠汽水瓶里的千岁同学 EP02

		// TMDB 搜索数据
		parser.SearchURL("弹珠汽水瓶里的千岁同学"): tmdbSearchChitose,
		parser.SearchURL("跨越种族与你相恋"):    tmdbSearchKoikoi,
		parser.SearchURL("桃源暗鬼"):        tmdbSearchTougen,
		parser.SearchURL("异世界四重奏"):      tmdbSearchIsekai,
		parser.SearchURL("异世界四重奏3"):     tmdbSearchIsekai,
		parser.SearchURL("败犬女主太多了！"):    tmdbSearchMakeine,

		// TMDB 详情数据
		parser.InfoURL(261343, "zh"): tmdbInfo261343, // 弹珠汽水瓶里的千岁同学
		parser.InfoURL(282662, "zh"): tmdbInfo282662, // 跨越种族与你相恋
		parser.InfoURL(253811, "zh"): tmdbInfo253811, // 桃源暗鬼
		parser.InfoURL(87478, "zh"):  tmdbInfo87478,  // 异世界四重奏
		parser.InfoURL(241535, "zh"): tmdbInfo241535, // 败犬女主太多了！
	}

	// RefreshRSS 测试数据 - 败犬女主太多了！所有 episode homepage 都指向同一个 bangumi 页面
	mikan3391Episodes := []string{
		"https://mikanani.me/Home/Episode/0651a36393eabaf6aee48624efc951983ebd3156",
		"https://mikanani.me/Home/Episode/ab30a8030a43ea333b25cc7fb564e33c1b09d5c8",
		"https://mikanani.me/Home/Episode/3285b4c9b3e7e67b68735005d2aa7c8e616c6331",
		"https://mikanani.me/Home/Episode/b7c2cd13372843a2559bba8d28581a5fbda53df6",
		"https://mikanani.me/Home/Episode/285d970a6b37211a81fe771fc9b002f049d4a16f",
		"https://mikanani.me/Home/Episode/a45d447ac2fc9bfbe0222b8c1123fa6ce3b590d8",
		"https://mikanani.me/Home/Episode/7cc27cb89b4f8912f86534452cf2e5a9cc3edeef",
		"https://mikanani.me/Home/Episode/d0b03f509efab8b1d78c1a83fa691c08d11142d8",
		"https://mikanani.me/Home/Episode/fc525e63fad30a985c13aa821c047e7e49be213c",
		"https://mikanani.me/Home/Episode/12604df10b2adda2f93538c55240404273eb4c69",
		"https://mikanani.me/Home/Episode/a93c8f4a7af75992a0ad998d91ad731ab582dc57",
		"https://mikanani.me/Home/Episode/5fd113dfa16dc2deac01be447bdf7fa96e1608be",
		"https://mikanani.me/Home/Episode/098f3e982c9d9326f4095dcb118f0f4ce6a1e758",
	}
	for _, ep := range mikan3391Episodes {
		fixtures[ep] = mikan3391HTML
	}

	client, err := network.New(
		network.WithTransport(network.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if body, ok := fixtures[req.URL.String()]; ok {
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     http.StatusText(http.StatusOK),
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(body)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     http.StatusText(http.StatusNotFound),
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		})),
		network.WithPerHostLimit(0, 0, 0),
		network.WithRetry(0, 0, 0),
	)
	if err != nil {
		panic(err)
	}
	network.SetDefault(client)

	os.Exit(m.Run())
}
