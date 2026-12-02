package parser

import (
	_ "embed"
	"testing"
)

//go:embed testdata/mikan_3599.html
var benchMikan3599HTML []byte

//go:embed testdata/mikan_3751.html
var benchMikan3751HTML []byte

//go:embed testdata/mikan_3790.html
var benchMikan3790HTML []byte

func BenchmarkFindRSSLink(b *testing.B) {
	parser := NewMikanParser()

	benchmarks := []struct {
		name     string
		htmlData []byte
	}{
		{"mikan_3599", benchMikan3599HTML},
		{"mikan_3751", benchMikan3751HTML},
		{"mikan_3790", benchMikan3790HTML},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				_ = parser.findRSSLink(bm.htmlData)
			}
		})
	}
}

// BenchmarkFindRSSLink_Parallel 测试并发性能
func BenchmarkFindRSSLink_Parallel(b *testing.B) {
	parser := NewMikanParser()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = parser.findRSSLink(benchMikan3751HTML)
		}
	})
}

// BenchmarkParseHTML 测试完整页面解析性能（RSS + 标题 + 封面）
func BenchmarkParseHTML(b *testing.B) {
	parser := NewMikanParser()
	const pageURL = "https://mikanani.me/Home/Episode/8c94c1699735481c8b2b18dba38908042f53adcc"

	benchmarks := []struct {
		name     string
		htmlData []byte
	}{
		{"mikan_3599", benchMikan3599HTML},
		{"mikan_3751", benchMikan3751HTML},
		{"mikan_3790", benchMikan3790HTML},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				_, _ = parser.parseHTML(bm.htmlData, pageURL)
			}
		})
	}
}
