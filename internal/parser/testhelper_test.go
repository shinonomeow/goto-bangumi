package parser

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/network"
)

func httpResponse(statusCode int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Status:     http.StatusText(statusCode),
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

// newTestParserWithHandler 创建注入自定义 RoundTripFunc 的独立 Parser，测试结束后自动关闭客户端。
// 请求走完整 network.Client 链路（包含 HTTP 状态码转 apperrors 与 JSON 反序列化），互不污染全局状态。
func newTestParserWithHandler(t *testing.T, fn network.RoundTripFunc, cfg *conf.RssParserConfig) *Parser {
	t.Helper()
	client, err := network.New(
		network.WithTransport(fn),
		network.WithPerHostLimit(0, 0, 0),
		network.WithRetry(0, 0, 0),
		network.WithNoCache(),
	)
	if err != nil {
		t.Fatalf("network.New() error = %v", err)
	}
	t.Cleanup(client.Close)
	return New(client, cfg)
}

// newTestParser 创建按 URL 回放真实 testdata 的独立 Parser；未登记的 URL 返回 404（模拟未收录）。
func newTestParser(t *testing.T, fixtures map[string][]byte, cfg *conf.RssParserConfig) *Parser {
	t.Helper()
	return newTestParserWithHandler(t, func(req *http.Request) (*http.Response, error) {
		if body, ok := fixtures[req.URL.String()]; ok {
			return httpResponse(http.StatusOK, body), nil
		}
		return httpResponse(http.StatusNotFound, nil), nil
	}, cfg)
}
