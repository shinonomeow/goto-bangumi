package network

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"goto-bangumi/internal/model"
)

const defaultProxyCheckURL = "https://cp.cloudflare.com/"

// ParseProxyURL 将代理配置解析为 *url.URL。
// 代理未启用时返回 (nil, nil)；配置非法时返回错误。
func ParseProxyURL(cfg *model.ProxyConfig) (*url.URL, error) {
	if cfg == nil || !cfg.Enable {
		return nil, nil
	}

	scheme := strings.ToLower(strings.TrimSpace(cfg.Type))
	switch scheme {
	case "http", "https", "socks5":
	default:
		return nil, fmt.Errorf("unsupported proxy type %q", cfg.Type)
	}

	host := strings.TrimSpace(cfg.Host)
	for _, prefix := range []string{"http://", "https://", "socks5://"} {
		host = strings.TrimPrefix(host, prefix)
	}
	host = strings.TrimSuffix(host, "/")
	if host == "" {
		return nil, fmt.Errorf("proxy host is empty")
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("invalid proxy port %d", cfg.Port)
	}

	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, strconv.Itoa(cfg.Port)),
	}
	if cfg.Username != "" {
		u.User = url.UserPassword(cfg.Username, cfg.Password)
	}
	return u, nil
}

// CheckProxy 测试代理连通性；targetURL 为空时使用默认检测地址。
func CheckProxy(ctx context.Context, cfg *model.ProxyConfig, targetURL string) error {
	proxyURL, err := ParseProxyURL(cfg)
	if err != nil {
		return err
	}
	if targetURL == "" {
		targetURL = defaultProxyCheckURL
	}

	tr := cloneDefaultTransport()
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   10 * time.Second,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("create proxy check request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("proxy connection failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("proxy check returned status %d", resp.StatusCode)
	}
	return nil
}
