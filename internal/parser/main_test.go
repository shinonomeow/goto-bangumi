package parser

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"

	"goto-bangumi/internal/network"
)

// TestMain 在所有测试运行前注入内存 mock Transport，避免依赖真实网络
func TestMain(m *testing.M) {
	fixtures := map[string][]byte{
		// TMDB 测试数据 - 狼与香辛料
		SearchURL("狼与香辛料"): tmdbSearchWolf,
		InfoURL(229676, "zh"): tmdbInfo229676,

		// TMDB 测试数据 - 百姓贵族
		SearchURL("百姓贵族"):  tmdbSearchHyakusho,
		SearchURL("★百姓贵族"): tmdbSearchHyakushoStar,

		// TMDB 测试数据 - 欢迎来到实力至上主义的教室
		SearchURL("欢迎来到实力至上主义的教室"): tmdbSearchClassroom,
		InfoURL(72517, "zh"):          tmdbInfoClassroom72517,

		// Mikan 测试数据
		"https://mikanani.me/Home/Episode/8c94c1699735481c8b2b18dba38908042f53adcc": mikan3751HTML,     // 拥有超常技能的异世界流浪美食家 第二季
		"https://mikanani.me/Home/Episode/f2340bae48a4c7eae1421190d603d4c889d490b7": mikan3790HTML,     // 妖怪旅馆营业中
		"https://mikanani.me/Home/Episode/8c2e3e9f7b71419a513d2647f5004f3a0f08a7f0": mikan3599HTML,     // 夏日口袋
		"https://mikanani.me/Home/Episode/699000310671bae565c37abb20d119824efeb6f0": mikanEdgeCaseHTML, // 边缘情况（无mikanID、无官方标题、无poster）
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
