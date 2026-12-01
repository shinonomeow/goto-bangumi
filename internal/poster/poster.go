// Package poster 管理番剧海报的下载与本地磁盘缓存。
// 下载直接复用 network.Client 的代理、单站点限速与重试，跳过 HTTP 内存缓存，
// 并对响应做图片魔数校验后以 SHA-256 文件名原子落盘。
package poster

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/network"
)

const (
	defaultPosterDir = "./data/posters"
	downloadTimeout  = 30 * time.Second
)

// Store 负责番剧海报的磁盘缓存与并发去重下载。
type Store struct {
	client *network.Client
	dir    string
	sf     singleflight.Group
}

// NewStore 创建海报缓存实例。client 为 nil 时使用 network.Default()，dir 为空时使用默认目录。
func NewStore(client *network.Client, dir string) *Store {
	if dir == "" {
		dir = defaultPosterDir
	}
	return &Store{
		client: client,
		dir:    dir,
	}
}

var (
	defaultOnce  sync.Once
	defaultStore *Store
)

// Default 返回使用默认目录与默认网络客户端的海报缓存实例。
func Default() *Store {
	defaultOnce.Do(func() {
		defaultStore = NewStore(nil, defaultPosterDir)
	})
	return defaultStore
}

// Load 使用默认 Store 加载海报，缓存未命中时自动下载并落盘。
func Load(ctx context.Context, rawURL string) ([]byte, error) {
	return Default().Load(ctx, rawURL)
}

// Path 返回指定 URL 对应的本地缓存文件路径（SHA-256 摘要，定长且防路径穿越）。
func (s *Store) Path(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:]))
}

// Load 从本地磁盘读取海报；若不存在则下载、校验为真图后原子落盘。
func (s *Store) Load(ctx context.Context, rawURL string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateHTTPURL(rawURL); err != nil {
		return nil, err
	}

	path := s.Path(rawURL)
	if data, err := os.ReadFile(path); err == nil {
		return data, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read cached poster: %w", err)
	}

	// 同 URL 并发下载去重，避免重复拉取
	ch := s.sf.DoChan(rawURL, func() (any, error) {
		if data, err := os.ReadFile(path); err == nil {
			return data, nil
		}

		reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), downloadTimeout)
		defer cancel()

		data, err := s.download(reqCtx, rawURL)
		if err != nil {
			return nil, err
		}

		if err := s.writeFileAtomic(path, data); err != nil {
			return nil, fmt.Errorf("save poster: %w", err)
		}
		slog.Debug("[poster] saved poster", "url", rawURL, "path", path)
		return data, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return bytes.Clone(res.Val.([]byte)), nil
	}
}

func (s *Store) httpClient() *network.Client {
	if s.client != nil {
		return s.client
	}
	return network.Default()
}

func (s *Store) download(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("create poster request: %w", err)}
	}

	// 直接调用 client.Do：跳过 HTTP 内存缓存，但自动复用代理、按站点限速与重试
	resp, err := s.httpClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &apperrors.NetworkError{Err: fmt.Errorf("download poster %s: %w", rawURL, err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &apperrors.NetworkError{
			Err:        fmt.Errorf("download poster %s: HTTP %d", rawURL, resp.StatusCode),
			StatusCode: resp.StatusCode,
		}
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &apperrors.NetworkError{
			Err:        fmt.Errorf("read poster body: %w", err),
			StatusCode: resp.StatusCode,
		}
	}

	if !isImage(data) {
		return nil, fmt.Errorf("response from %s is not a valid image (detected %s)", rawURL, http.DetectContentType(data))
	}
	return data, nil
}

// writeFileAtomic 在同目录写临时文件再 Rename，避免并发读到半截文件或中断留下永久坏图。
func (s *Store) writeFileAtomic(dst string, data []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".poster-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// isImage 通过魔数校验是否为常见图片格式，避免将网站返回的 HTML 错误页误存为海报。
func isImage(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	if strings.HasPrefix(http.DetectContentType(data), "image/") {
		return true
	}
	// 兼容 AVIF（ISOBMFF ftyp box）
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		return brand == "avif" || brand == "avis"
	}
	return false
}

func validateHTTPURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid poster URL %q: %w", rawURL, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid poster URL %q: must be http or https", rawURL)
	}
	return nil
}
