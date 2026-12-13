package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/network"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/poster"
	"goto-bangumi/internal/rss"
)

// fakeProgram 用于 API 层单测，模拟后台程序状态、重载、刷新与下载器操作。
type fakeProgram struct {
	mu                sync.Mutex
	running           bool
	startErr          error
	stopErr           error
	reloadErr         error
	checkErr          error
	refreshAllErr     error
	refreshOneErr     error
	deleteDownloadErr error

	reloadCount        int
	refreshAllCnt      int
	refreshedIDs       []uint
	deletedHashes      []string
	submittedLinks     []string
	retriedLinks       []string
	canceledLinks      []string
	canceledBangumiIDs []uint
	submitDownloadErr  error
	retryTorrentErr    error
	db                 *database.DB
}

func (f *fakeProgram) IsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *fakeProgram) Start(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	f.running = true
	return nil
}

func (f *fakeProgram) Stop(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return f.stopErr
	}
	f.running = false
	return nil
}

func (f *fakeProgram) Reload(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reloadCount++
	if f.reloadErr != nil {
		return f.reloadErr
	}
	f.running = true
	return nil
}

func (f *fakeProgram) CheckDownloader(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkErr
}

func (f *fakeProgram) RefreshAllRSS(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshAllCnt++
	return f.refreshAllErr
}

func (f *fakeProgram) RefreshRSS(_ context.Context, item *model.RSSFeed) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshedIDs = append(f.refreshedIDs, item.ID)
	return f.refreshOneErr
}

func (f *fakeProgram) DeleteDownloads(_ context.Context, hashes []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteDownloadErr != nil {
		return f.deleteDownloadErr
	}
	f.deletedHashes = append(f.deletedHashes, hashes...)
	return nil
}

func (f *fakeProgram) SubmitDownload(ctx context.Context, torrent *model.Torrent, _ *model.Anime) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitDownloadErr != nil {
		return f.submitDownloadErr
	}
	if f.db != nil {
		_ = f.db.Torrent.Create(ctx, torrent)
	}
	f.submittedLinks = append(f.submittedLinks, torrent.Link)
	return nil
}

func (f *fakeProgram) RetryTorrent(_ context.Context, link string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retryTorrentErr != nil {
		return f.retryTorrentErr
	}
	f.retriedLinks = append(f.retriedLinks, link)
	return nil
}

func (f *fakeProgram) CancelTorrent(_ context.Context, link string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceledLinks = append(f.canceledLinks, link)
}

func (f *fakeProgram) CancelAnimeTorrents(_ context.Context, ids []uint) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceledBangumiIDs = append(f.canceledBangumiIDs, ids...)
}

// staticRSSGetter 模拟 RSS 拉取，按 URL 返回固定 XML。
type staticRSSGetter struct {
	feeds map[string][]byte
}

func (g *staticRSSGetter) Get(_ context.Context, rawURL string) ([]byte, error) {
	data, ok := g.feeds[rawURL]
	if !ok {
		return nil, errors.New("feed not found: " + rawURL)
	}
	return data, nil
}

type apiTestEnv struct {
	t           *testing.T
	srv         *Server
	db          *database.DB
	prog        *fakeProgram
	cfgMu       sync.Mutex
	cfg         *conf.Config
	logMu       sync.Mutex
	logContent  string
	shutdownHit atomic.Bool
	rssGetter   *staticRSSGetter
	lastNotify  *conf.NotificationConfig
	notifyErr   error
}

func newAPITestEnv(t *testing.T, extraOpts ...Option) *apiTestEnv {
	t.Helper()

	dsn := ":memory:"
	db, err := database.NewDB(&dsn)
	if err != nil {
		t.Fatalf("NewDB error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	env := &apiTestEnv{
		t:    t,
		db:   db,
		prog: &fakeProgram{running: true, db: db},
		cfg: &conf.Config{
			Program: conf.ProgramConfig{
				RssTime:     600,
				WebuiPort:   7892,
				PassWord:    "adminadmin",
				DebugEnable: false,
			},
			Downloader: conf.DownloaderConfig{
				Type:      "clouddrive2",
				Host:      "127.0.0.1:19798",
				Token:     "secret-token",
				SavePath:  "/downloads/Bangumi",
				MediaPath: "/media/Bangumi",
				Ssl:       false,
			},
			Parser: conf.RssParserConfig{
				Enable:         true,
				Filter:         []string{"720p"},
				Include:        []string{"1080p"},
				Language:       "zh",
				MikanCustomURL: "mikanani.me",
				TmdbAPIKey:     "tmdb-key-123",
			},
			Rename: conf.BangumiRenameConfig{
				Enable:       true,
				EpsComplete:  true,
				RenameMethod: "advanced",
				Year:         true,
				Group:        true,
			},
			Notification: conf.NotificationConfig{
				Enable: false,
				Type:   "telegram",
				Token:  "bot-token",
				ChatID: "123456",
			},
			Proxy: conf.ProxyConfig{
				Enable: false,
				Type:   "http",
				Host:   "127.0.0.1",
				Port:   7890,
			},
		},
		logContent: "[2026-12-01 22:00:00] INFO:   started\n",
		rssGetter:  &staticRSSGetter{feeds: map[string][]byte{}},
	}

	opts := []Option{
		WithDB(db),
		WithProgram(env.prog),
		WithConfigStore(
			func() *conf.Config {
				env.cfgMu.Lock()
				defer env.cfgMu.Unlock()
				cp := *env.cfg
				cp.Parser.Filter = slices.Clone(env.cfg.Parser.Filter)
				cp.Parser.Include = slices.Clone(env.cfg.Parser.Include)
				return &cp
			},
			func(fn func(*conf.Config)) error {
				env.cfgMu.Lock()
				defer env.cfgMu.Unlock()
				fn(env.cfg)
				return nil
			},
		),
		WithLogStore(
			func() (string, error) {
				env.logMu.Lock()
				defer env.logMu.Unlock()
				return env.logContent, nil
			},
			func() error {
				env.logMu.Lock()
				defer env.logMu.Unlock()
				env.logContent = ""
				return nil
			},
		),
		WithTestNotifier(func(_ context.Context, cfg *conf.NotificationConfig) error {
			env.lastNotify = cfg
			return env.notifyErr
		}),
		WithRSSClient(rss.NewClient(env.rssGetter)),
		WithShutdown(func() { env.shutdownHit.Store(true) }),
		WithVersion("1.2.3-test"),
	}
	opts = append(opts, extraOpts...)

	env.srv = NewServer(7892, nil, opts...)
	return env
}

func (e *apiTestEnv) login(password string) (*httptest.ResponseRecorder, *http.Cookie) {
	e.t.Helper()
	form := url.Values{"password": {password}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == authCookieName {
			return rec, c
		}
	}
	return rec, nil
}

func (e *apiTestEnv) doJSON(method, target string, cookie *http.Cookie, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAuthFlow_PasswordOnly(t *testing.T) {
	env := newAPITestEnv(t)

	// 1. 未登录访问受保护接口应返回 401
	rec := env.doJSON(http.MethodGet, "/api/v1/status", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /status = %d, want 401", rec.Code)
	}

	// 2. 错误密码登录应返回 401
	rec, cookie := env.login("wrongpass")
	if rec.Code != http.StatusUnauthorized || cookie != nil {
		t.Fatalf("wrong password login code=%d cookie=%v, want 401 and nil cookie", rec.Code, cookie)
	}

	// 3. 正确密码登录返回 token 与 HttpOnly Cookie
	rec, cookie = env.login("adminadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	if cookie == nil || !cookie.HttpOnly || cookie.Value == "" {
		t.Fatalf("expected HttpOnly token cookie, got %+v", cookie)
	}

	// 4. 刷新 token 成功
	rec = env.doJSON(http.MethodGet, "/api/v1/auth/refresh_token", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh_token status = %d, want 200", rec.Code)
	}

	// 5. 修改密码少于 8 位应拒绝（406）
	rec = env.doJSON(http.MethodPost, "/api/v1/auth/update", cookie, map[string]string{"password": "short"})
	if rec.Code != http.StatusNotAcceptable {
		t.Fatalf("short password update status = %d, want 406", rec.Code)
	}

	// 6. 修改密码成功后，旧 Cookie 应立即失效，新 Cookie 生效
	rec = env.doJSON(http.MethodPost, "/api/v1/auth/update", cookie, map[string]string{"password": "newpassword123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update password status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	var newCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == authCookieName {
			newCookie = c
		}
	}
	if newCookie == nil {
		t.Fatal("expected refreshed cookie after password update")
	}
	// 旧 cookie 必须失效
	if r := env.doJSON(http.MethodGet, "/api/v1/status", cookie, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie after password change = %d, want 401", r.Code)
	}
	// 新 cookie 有效
	if r := env.doJSON(http.MethodGet, "/api/v1/status", newCookie, nil); r.Code != http.StatusOK {
		t.Fatalf("new cookie after password change = %d, want 200", r.Code)
	}

	// 7. 登出应清除 cookie
	rec = env.doJSON(http.MethodGet, "/api/v1/auth/logout", newCookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == authCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout did not clear token cookie")
	}
}

func TestProgramAndLogEndpoints(t *testing.T) {
	env := newAPITestEnv(t)
	_, cookie := env.login("adminadmin")

	// Status
	rec := env.doJSON(http.MethodGet, "/api/v1/status", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status = %d", rec.Code)
	}
	var st programStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if !st.Status || st.Version != "1.2.3-test" {
		t.Fatalf("status = %+v, want running=true version=1.2.3-test", st)
	}

	// Stop -> status false -> Start -> status true -> Restart
	if rec := env.doJSON(http.MethodGet, "/api/v1/stop", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /stop = %d", rec.Code)
	}
	if env.prog.IsRunning() {
		t.Fatal("program should be stopped")
	}
	if rec := env.doJSON(http.MethodGet, "/api/v1/start", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /start = %d", rec.Code)
	}
	if !env.prog.IsRunning() {
		t.Fatal("program should be running")
	}
	if rec := env.doJSON(http.MethodGet, "/api/v1/restart", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /restart = %d", rec.Code)
	}
	if env.prog.reloadCount != 1 {
		t.Fatalf("reloadCount = %d, want 1", env.prog.reloadCount)
	}

	// Check downloader
	rec = env.doJSON(http.MethodGet, "/api/v1/check/downloader", cookie, nil)
	if strings.TrimSpace(rec.Body.String()) != "true" {
		t.Fatalf("check/downloader = %q, want true", rec.Body.String())
	}
	env.prog.checkErr = errors.New("connection refused")
	rec = env.doJSON(http.MethodGet, "/api/v1/check/downloader", cookie, nil)
	if strings.TrimSpace(rec.Body.String()) != "false" {
		t.Fatalf("check/downloader on error = %q, want false", rec.Body.String())
	}

	// Log get & clear
	rec = env.doJSON(http.MethodGet, "/api/v1/log", cookie, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "started") {
		t.Fatalf("GET /log code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = env.doJSON(http.MethodGet, "/api/v1/log/clear", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /log/clear = %d", rec.Code)
	}
	rec = env.doJSON(http.MethodGet, "/api/v1/log", cookie, nil)
	if rec.Body.String() != "" {
		t.Fatalf("GET /log after clear = %q, want empty", rec.Body.String())
	}

	// Shutdown
	rec = env.doJSON(http.MethodGet, "/api/v1/shutdown", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /shutdown = %d", rec.Code)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for !env.shutdownHit.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !env.shutdownHit.Load() {
		t.Fatal("shutdown callback was not invoked")
	}
}

func TestConfigAndTestNotifyEndpoints(t *testing.T) {
	env := newAPITestEnv(t)
	_, cookie := env.login("adminadmin")

	// GET config
	rec := env.doJSON(http.MethodGet, "/api/v1/config/get", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /config/get = %d", rec.Code)
	}
	// 确认不会返回 password 字段，且结构含 rename / tmdb_api_key / downloader.token
	raw := rec.Body.String()
	if strings.Contains(raw, "adminadmin") {
		t.Fatal("GET /config/get leaked password")
	}
	if strings.Contains(raw, "experimental_openai") || strings.Contains(raw, "bangumi_manage") {
		t.Fatalf("GET /config/get contains deprecated keys: %s", raw)
	}

	var got configDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if got.Downloader.Type != "clouddrive2" || got.Downloader.Token != "secret-token" || got.Downloader.MediaPath != "/media/Bangumi" {
		t.Fatalf("unexpected downloader config: %+v", got.Downloader)
	}
	if got.RSSParser.TmdbAPIKey != "tmdb-key-123" {
		t.Fatalf("unexpected tmdb_api_key: %q", got.RSSParser.TmdbAPIKey)
	}
	if !got.Rename.Year || !got.Rename.Group || got.Rename.RenameMethod != "advanced" {
		t.Fatalf("unexpected rename config: %+v", got.Rename)
	}

	// PATCH config 应保留原密码并保存修改
	got.Program.DebugEnable = true
	got.Downloader.Token = "updated-token"
	got.RSSParser.TmdbAPIKey = "new-tmdb-key"
	got.Rename.Year = false
	rec = env.doJSON(http.MethodPatch, "/api/v1/config/update", cookie, got)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /config/update = %d, body=%s", rec.Code, rec.Body.String())
	}
	if env.cfg.Program.PassWord != "adminadmin" {
		t.Fatalf("config update overwrote password: %q", env.cfg.Program.PassWord)
	}
	if !env.cfg.Program.DebugEnable || env.cfg.Downloader.Token != "updated-token" || env.cfg.Parser.TmdbAPIKey != "new-tmdb-key" || env.cfg.Rename.Year {
		t.Fatalf("config not persisted as expected: %+v", env.cfg)
	}

	// POST test_notify
	notifyReq := notificationConfigDTO{Enable: true, Type: "telegram", Token: "t1", ChatID: "c1"}
	rec = env.doJSON(http.MethodPost, "/api/v1/config/test_notify", cookie, notifyReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /config/test_notify = %d, body=%s", rec.Code, rec.Body.String())
	}
	if env.lastNotify == nil || env.lastNotify.Token != "t1" || env.lastNotify.ChatID != "c1" {
		t.Fatalf("test notifier received %+v", env.lastNotify)
	}
}

func TestRSSEndpoints(t *testing.T) {
	env := newAPITestEnv(t)
	_, cookie := env.login("adminadmin")

	const feedURL = "https://mikanani.me/RSS/MyBangumi?token=abc"
	env.rssGetter.feeds[feedURL] = []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Mikan Project - 我的番组</title>
    <item>
      <title>[ANi] 败犬女主太多了 - 01 [1080P][Baha][WEB-DL]</title>
      <link>https://mikanani.me/Home/Episode/ep1</link>
      <enclosure type="application/x-bittorrent" url="https://mikanani.me/Download/ep1.torrent" />
    </item>
  </channel>
</rss>`)

	// 1. Add RSS（name 为空时自动读取 RSS title，enabled 默认 true）
	rec := env.doJSON(http.MethodPost, "/api/v1/rss/add", cookie, rssDTO{
		URL:       feedURL,
		Aggregate: true,
		Parser:    "mikan",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/add = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 重复添加返回 406
	rec = env.doJSON(http.MethodPost, "/api/v1/rss/add", cookie, rssDTO{URL: feedURL})
	if rec.Code != http.StatusNotAcceptable {
		t.Fatalf("duplicate POST /rss/add = %d, want 406", rec.Code)
	}

	// 2. List RSS
	rec = env.doJSON(http.MethodGet, "/api/v1/rss", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rss = %d", rec.Code)
	}
	var list []rssDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal rss list: %v", err)
	}
	if len(list) != 1 || list[0].Name != "Mikan Project - 我的番组" || !list[0].Enabled {
		t.Fatalf("unexpected rss list: %+v", list)
	}
	if list[0].Source != string(rss.SourceMikan) || list[0].Scope != string(rss.ScopeMulti) || !list[0].Aggregate {
		t.Fatalf("unexpected rss source/scope/aggregate: %+v", list[0])
	}
	rssID := list[0].ID

	// 3. Get RSS torrents（并合并数据库已完成状态）
	_ = env.db.Torrent.Create(context.Background(), &model.Torrent{
		Link:   "https://mikanani.me/Download/ep1.torrent",
		Name:   "[ANi] 败犬女主太多了 - 01 [1080P][Baha][WEB-DL]",
		Status: model.TorrentCompleted,
	})
	rec = env.doJSON(http.MethodGet, "/api/v1/rss/torrent/1", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rss/torrent/1 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var torrents []rssTorrentDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &torrents); err != nil {
		t.Fatalf("unmarshal rss torrents: %v", err)
	}
	if len(torrents) != 1 || !torrents[0].Downloaded || !torrents[0].Renamed {
		t.Fatalf("unexpected rss torrents: %+v", torrents)
	}

	// 4. Refresh all & single
	if rec := env.doJSON(http.MethodGet, "/api/v1/rss/refresh/all", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /rss/refresh/all = %d", rec.Code)
	}
	if rec := env.doJSON(http.MethodGet, "/api/v1/rss/refresh/1", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /rss/refresh/1 = %d", rec.Code)
	}
	if env.prog.refreshAllCnt != 1 || len(env.prog.refreshedIDs) != 1 || env.prog.refreshedIDs[0] != rssID {
		t.Fatalf("unexpected refresh calls: all=%d ids=%v", env.prog.refreshAllCnt, env.prog.refreshedIDs)
	}

	// 5. Disable / Enable / Update / Delete
	if rec := env.doJSON(http.MethodPost, "/api/v1/rss/disable/many", cookie, []uint{rssID}); rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/disable/many = %d", rec.Code)
	}
	gotItem, _ := env.db.RSS.GetByID(context.Background(), rssID)
	if gotItem.Enabled {
		t.Fatal("RSS should be disabled")
	}
	if rec := env.doJSON(http.MethodPost, "/api/v1/rss/enable/many", cookie, []uint{rssID}); rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/enable/many = %d", rec.Code)
	}
	gotItem, _ = env.db.RSS.GetByID(context.Background(), rssID)
	if !gotItem.Enabled {
		t.Fatal("RSS should be enabled")
	}
	if rec := env.doJSON(http.MethodPatch, "/api/v1/rss/update/1", cookie, rssDTO{
		Name:    "Updated RSS",
		URL:     feedURL,
		Parser:  "tmdb",
		Enabled: true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("PATCH /rss/update/1 = %d", rec.Code)
	}
	if rec := env.doJSON(http.MethodPost, "/api/v1/rss/delete/many", cookie, []uint{rssID}); rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/delete/many = %d", rec.Code)
	}
	remaining, _ := env.db.RSS.List(context.Background())
	if len(remaining) != 0 {
		t.Fatalf("expected 0 RSS after delete, got %d", len(remaining))
	}
}

func TestAddRSS_AutoDetectSourceAndScope(t *testing.T) {
	env := newAPITestEnv(t)
	_, cookie := env.login("adminadmin")

	cases := []struct {
		name          string
		url           string
		reqAggregate  bool
		xml           string
		wantSource    rss.Source
		wantScope     rss.Scope
		wantAggregate bool
	}{
		{
			name:         "Mikan 单番单组自动判为非聚合",
			url:          "https://mikanani.me/RSS/Bangumi?bangumiId=4059&subgroupid=370",
			reqAggregate: true,
			xml: `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0"><channel><title>Mikan Project - FX战士久留美</title></channel></rss>`,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:         "Mikan 单番多组自动判为聚合",
			url:          "https://mikanani.me/RSS/Bangumi?bangumiId=4059",
			reqAggregate: false,
			xml: `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0"><channel><title>Mikan Project - FX战士久留美</title></channel></rss>`,
			wantSource:    rss.SourceMikan,
			wantScope:     rss.ScopeBangumi,
			wantAggregate: true,
		},
		{
			name:         "AniBT 单番单组自动判为非聚合",
			url:          "https://anibt.net/rss/anime.xml?bgmId=622288&groupSlug=sakurato",
			reqAggregate: true,
			xml: `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>桜都字幕组 · FX战士久留美</title><description>AniBT RSS feed for bgmId 622288 from sakurato</description></channel></rss>`,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeBangumiSubgroup,
			wantAggregate: false,
		},
		{
			name:         "AniBT 多番单组自动判为聚合",
			url:          "https://anibt.net/rss/group/ani.xml",
			reqAggregate: false,
			xml: `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>ANi · AniBT</title><description>Latest releases by ANi</description></channel></rss>`,
			wantSource:    rss.SourceAniBT,
			wantScope:     rss.ScopeSubgroup,
			wantAggregate: true,
		},
		{
			name:         "通用站点未知类型自动判为聚合",
			url:          "https://nyaa.si/?page=rss",
			reqAggregate: false,
			xml: `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Nyaa - Home - Torrent File RSS</title></channel></rss>`,
			wantSource:    rss.SourceUnknown,
			wantScope:     rss.ScopeUnknown,
			wantAggregate: true,
		},
	}

	for _, tc := range cases {
		env.rssGetter.feeds[tc.url] = []byte(tc.xml)
		rec := env.doJSON(http.MethodPost, "/api/v1/rss/add", cookie, rssDTO{
			URL:       tc.url,
			Aggregate: tc.reqAggregate,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: POST /rss/add = %d, body=%s", tc.name, rec.Code, rec.Body.String())
		}

		got, err := env.db.RSS.GetByURL(context.Background(), tc.url)
		if err != nil {
			t.Fatalf("%s: GetByURL error = %v", tc.name, err)
		}
		if got.Source != string(tc.wantSource) {
			t.Errorf("%s: Source = %q, want %q", tc.name, got.Source, tc.wantSource)
		}
		if got.Scope != string(tc.wantScope) {
			t.Errorf("%s: Scope = %q, want %q", tc.name, got.Scope, tc.wantScope)
		}
		if got.IsAggregate() != tc.wantAggregate {
			t.Errorf("%s: IsAggregate() = %v, want %v", tc.name, got.IsAggregate(), tc.wantAggregate)
		}
	}

	// 更新 RSS URL 时应重新识别 Source / Scope / Aggregate
	target, err := env.db.RSS.GetByURL(context.Background(), "https://nyaa.si/?page=rss")
	if err != nil {
		t.Fatalf("GetByURL nyaa error = %v", err)
	}
	const newURL = "https://anibt.net/rss/subscriptions.xml?key=test"
	env.rssGetter.feeds[newURL] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>AniBT Subscriptions</title></channel></rss>`)
	rec := env.doJSON(http.MethodPatch, "/api/v1/rss/update/"+strconv.Itoa(int(target.ID)), cookie, rssDTO{
		Name:      "My AniBT",
		URL:       newURL,
		Aggregate: false,
		Parser:    "tmdb",
		Enabled:   true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /rss/update = %d, body=%s", rec.Code, rec.Body.String())
	}
	updated, err := env.db.RSS.GetByID(context.Background(), target.ID)
	if err != nil {
		t.Fatalf("GetByID updated error = %v", err)
	}
	if updated.Source != string(rss.SourceAniBT) || updated.Scope != string(rss.ScopeMulti) || !updated.IsAggregate() {
		t.Fatalf("updated rss meta = %+v, want anibt/multi/aggregate=true", updated)
	}
}

func TestBangumiAndPosterEndpoints(t *testing.T) {
	// 模拟远程海报服务，返回合法 PNG 魔数头（使用自定义 Transport 避免绑定端口）
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	}
	const posterURL = "https://mikanani.me/images/Bangumi/202407/makeine.png"

	netClient, err := network.New(
		network.WithTransport(network.RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Content-Type": []string{"image/png"}},
				Body:       io.NopCloser(bytes.NewReader(pngBytes)),
			}, nil
		})),
		network.WithPerHostLimit(0, 0, 0),
		network.WithRetry(0, 0, 0),
	)
	if err != nil {
		t.Fatalf("network.New error: %v", err)
	}
	t.Cleanup(netClient.Close)
	pStore := poster.NewStore(netClient, t.TempDir())

	env := newAPITestEnv(t, WithPosterStore(pStore))
	_, cookie := env.login("adminadmin")

	rssFeed := &model.RSSFeed{
		Name:    "败犬源",
		URL:     "https://mikanani.me/RSS/1",
		Enabled: true,
	}
	if err := env.db.RSS.Create(context.Background(), rssFeed); err != nil {
		t.Fatalf("RSS.Create error: %v", err)
	}
	b := &model.Anime{
		Title:         "败犬女主太多了",
		Year:          "2024",
		Season:        1,
		PosterURL:     posterURL,
		TotalEpisodes: 12,
		Enabled:       true,
		TitleMappings: []model.TitleMapping{
			{
				NormTitle: "败犬女主太多了",
				RawTitle:  "败犬女主太多了",
				Season:    1,
				Subgroup:  "ANi",
			},
		},
		Subscriptions: []model.Subscription{
			{
				RSSID:         model.UintPtr(rssFeed.ID),
				Subgroup:      "ANi",
				IncludeFilter: "1080p",
				ExcludeFilter: "720p",
				Resolution:    "1080p",
				Subtitle:      "CHS",
				SourceTag:     "WEB-DL",
				Enabled:       true,
			},
		},
	}
	if err := env.db.Anime.Create(context.Background(), b); err != nil {
		t.Fatalf("Anime.Create error: %v", err)
	}
	_ = env.db.Episode.MarkDownloaded(context.Background(), model.Episode{
		AnimeID:    b.ID,
		Number:     1,
		Downloaded: true,
	})
	// 关联一个种子，测试 file=true 删除
	_ = env.db.Torrent.Create(context.Background(), &model.Torrent{
		Link:        "https://mikanani.me/Download/b1.torrent",
		DownloadUID: "hash-abc-123",
		AnimeID:     model.UintPtr(b.ID),
	})

	// 1. Get all
	rec := env.doJSON(http.MethodGet, "/api/v1/bangumi/get/all", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /bangumi/get/all = %d", rec.Code)
	}
	var all []bangumiDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatalf("unmarshal bangumi list: %v", err)
	}
	if len(all) != 1 || all[0].GroupName != "ANi" || all[0].PosterLink != "posters/1" || all[0].Deleted {
		t.Fatalf("unexpected bangumi dto: %+v", all)
	}
	if all[0].TotalEpisodes != 12 || all[0].DownloadedEpisodes != 1 {
		t.Fatalf("expected progress 1/12, got %d/%d", all[0].DownloadedEpisodes, all[0].TotalEpisodes)
	}

	// 2. Get poster via /api/v1/bangumi/posters/1
	rec = env.doJSON(http.MethodGet, "/api/v1/bangumi/posters/1", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /bangumi/posters/1 = %d", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("poster bytes mismatch")
	}

	// 3. Update bangumi（用户手改标题落入 CustomTitle，回传 posters/1 不覆盖真实远程 URL，Offset 写入 Subscription）
	updated := all[0]
	updated.OfficialTitle = "败犬女主太多了！"
	updated.Offset = 2
	rec = env.doJSON(http.MethodPatch, "/api/v1/bangumi/update/1", cookie, updated)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /bangumi/update/1 = %d, body=%s", rec.Code, rec.Body.String())
	}
	stored, err := env.db.Anime.GetByID(context.Background(), b.ID)
	if err != nil {
		t.Fatalf("Anime.GetByID error: %v", err)
	}
	if stored.CustomTitle != "败犬女主太多了！" || stored.Title != "败犬女主太多了" || stored.PosterURL != posterURL {
		t.Fatalf("unexpected stored anime after update: %+v", stored)
	}
	if len(stored.Subscriptions) != 1 || stored.Subscriptions[0].Offset != 2 {
		t.Fatalf("unexpected stored subscription after update: %+v", stored.Subscriptions)
	}

	// 4. Refresh posters
	if rec := env.doJSON(http.MethodGet, "/api/v1/bangumi/refresh/poster/all", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /bangumi/refresh/poster/all = %d", rec.Code)
	}

	// 5. Disable -> still visible in get/all with deleted=true -> Enable -> deleted=false
	if rec := env.doJSON(http.MethodDelete, "/api/v1/bangumi/disable/1?file=false", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /bangumi/disable/1 = %d", rec.Code)
	}
	rec = env.doJSON(http.MethodGet, "/api/v1/bangumi/get/1", cookie, nil)
	var disabledDTO bangumiDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &disabledDTO)
	if !disabledDTO.Deleted {
		t.Fatal("expected deleted=true after disable")
	}
	if rec := env.doJSON(http.MethodGet, "/api/v1/bangumi/enable/1", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /bangumi/enable/1 = %d", rec.Code)
	}
	rec = env.doJSON(http.MethodGet, "/api/v1/bangumi/get/1", cookie, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &disabledDTO)
	if disabledDTO.Deleted {
		t.Fatal("expected deleted=false after enable")
	}

	// 6. Hard delete with file=true should call downloader.Delete
	if rec := env.doJSON(http.MethodDelete, "/api/v1/bangumi/delete/1?file=true", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /bangumi/delete/1 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(env.prog.deletedHashes) != 1 || env.prog.deletedHashes[0] != "hash-abc-123" {
		t.Fatalf("deletedHashes = %v, want [hash-abc-123]", env.prog.deletedHashes)
	}
	listAfter, _ := env.db.Anime.List(context.Background())
	if len(listAfter) != 0 {
		t.Fatalf("expected 0 animes after hard delete, got %d", len(listAfter))
	}

	// 7. Reset all
	_ = env.db.Anime.Create(context.Background(), &model.Anime{Title: "测试重置", Season: 1})
	if rec := env.doJSON(http.MethodGet, "/api/v1/bangumi/reset/all", cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /bangumi/reset/all = %d", rec.Code)
	}
	listAfter, _ = env.db.Anime.List(context.Background())
	if len(listAfter) != 0 {
		t.Fatalf("expected 0 animes after reset/all, got %d", len(listAfter))
	}
}

func TestSingleBangumiRSSFlowAndTorrentEndpoints(t *testing.T) {
	const feedURL = "https://mikanani.me/RSS/Bangumi?bangumiId=3391&subgroupid=583"
	const posterURL = "https://mikanani.me/images/Bangumi/202407/makeine.jpg"

	env := newAPITestEnv(t, WithTorrentAnalyser(func(_ context.Context, _ parser.AnalyseInput) (*parser.AnalyseResult, error) {
		return &parser.AnalyseResult{
			Meta: &parser.TitleMeta{
				Title:      "败犬女主太多了",
				Season:     1,
				Group:      "ANi",
				Resolution: "1080p",
			},
			Anime: &model.Anime{
				Title:     "败犬女主太多了",
				Year:      "2024",
				Season:    1,
				PosterURL: posterURL,
				Enabled:   true,
			},
			IncludeFilter: "1080p",
			ExcludeFilter: "720p",
		}, nil
	}))
	_, cookie := env.login("adminadmin")

	env.rssGetter.feeds[feedURL] = []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Mikan Project - 败犬女主太多了</title>
    <item>
      <title>[ANi] 败犬女主太多了 - 01 [1080p]</title>
      <link>https://mikanani.me/Home/Episode/1</link>
      <enclosure type="application/x-bittorrent" url="https://mikanani.me/Download/makeine_01.torrent" />
    </item>
    <item>
      <title>[ANi] 败犬女主太多了 - 02 [720p]</title>
      <link>https://mikanani.me/Home/Episode/2</link>
      <enclosure type="application/x-bittorrent" url="https://mikanani.me/Download/makeine_02_720p.torrent" />
    </item>
    <item>
      <title>[ANi] 败犬女主太多了 - 03 [1080p]</title>
      <link>https://mikanani.me/Home/Episode/3</link>
      <enclosure type="application/x-bittorrent" url="https://mikanani.me/Download/makeine_03.torrent" />
    </item>
  </channel>
</rss>`)

	// 1. POST /api/v1/rss/analysis 应返回预览规则且保留原始远程海报 URL
	rec := env.doJSON(http.MethodPost, "/api/v1/rss/analysis", cookie, rssDTO{
		URL:    feedURL,
		Parser: "mikan",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/analysis = %d, body=%s", rec.Code, rec.Body.String())
	}
	var preview bangumiDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("unmarshal analysis preview: %v", err)
	}
	if preview.OfficialTitle != "败犬女主太多了" || preview.PosterLink != posterURL || preview.GroupName != "ANi" {
		t.Fatalf("unexpected analysis preview: %+v", preview)
	}

	// 2. POST /api/v1/rss/collect 应保存番剧并仅提交符合 1080p 且不含 720p 的 2 个种子
	rec = env.doJSON(http.MethodPost, "/api/v1/rss/collect", cookie, preview)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/collect = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(env.prog.submittedLinks) != 2 {
		t.Fatalf("submittedLinks = %v, want 2 torrents", env.prog.submittedLinks)
	}

	// 3. POST /api/v1/rss/subscribe 应同时保存 RSS 并触发一次刷新
	rec = env.doJSON(http.MethodPost, "/api/v1/rss/subscribe", cookie, subscribeRequest{
		Data: preview,
		RSS: rssDTO{
			URL:       feedURL,
			Name:      "",
			Aggregate: false,
			Parser:    "mikan",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /rss/subscribe = %d, body=%s", rec.Code, rec.Body.String())
	}
	rssList, _ := env.db.RSS.List(context.Background())
	if len(rssList) != 1 || rssList[0].Name != "败犬女主太多了" || !rssList[0].Enabled {
		t.Fatalf("unexpected subscribed rss: %+v", rssList)
	}
	if rssList[0].Source != string(rss.SourceMikan) || rssList[0].Scope != string(rss.ScopeBangumiSubgroup) || rssList[0].IsAggregate() {
		t.Fatalf("unexpected subscribed rss source/scope/aggregate: %+v", rssList[0])
	}
	if len(env.prog.refreshedIDs) != 1 {
		t.Fatalf("expected subscribe to trigger 1 RefreshRSS, got %v", env.prog.refreshedIDs)
	}

	// 4. GET /api/v1/torrent/get_all?_id=1 应返回数据库中 2 条 + RSS 中未入库的 720p 那 1 条 = 共 3 条
	rec = env.doJSON(http.MethodGet, "/api/v1/torrent/get_all?_id=1", cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /torrent/get_all = %d, body=%s", rec.Code, rec.Body.String())
	}
	var torrents []rssTorrentDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &torrents); err != nil {
		t.Fatalf("unmarshal torrents: %v", err)
	}
	if len(torrents) != 3 {
		t.Fatalf("expected 3 merged torrents, got %d: %+v", len(torrents), torrents)
	}

	// 5. POST /api/v1/torrent/download?_id=1 手动下载第 2 集
	rec = env.doJSON(http.MethodPost, "/api/v1/torrent/download?_id=1", cookie, rssTorrentDTO{
		Name:     "[ANi] 败犬女主太多了 - 02 [720p]",
		URL:      "https://mikanani.me/Download/makeine_02_720p.torrent",
		Homepage: "https://mikanani.me/Home/Episode/2",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /torrent/download = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(env.prog.submittedLinks) != 3 {
		t.Fatalf("submittedLinks after manual download = %v, want 3", env.prog.submittedLinks)
	}

	// 6. POST /api/v1/torrent/disable 取消在途任务并将种子标记为 disabled（兼容 DTO 仍返回 downloaded+renamed）
	disableURL := "/api/v1/torrent/disable?_id=1&name=ep02&url=" + url.QueryEscape("https://mikanani.me/Download/makeine_02_720p.torrent")
	rec = env.doJSON(http.MethodPost, disableURL, cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /torrent/disable = %d, body=%s", rec.Code, rec.Body.String())
	}
	gotTorrent, err := env.db.Torrent.GetByURL(context.Background(), "https://mikanani.me/Download/makeine_02_720p.torrent")
	if err != nil || gotTorrent.Status != model.TorrentDisabled || !gotTorrent.IsDownloaded() || !gotTorrent.IsRenamed() {
		t.Fatalf("expected disabled torrent status=disabled, got %+v err=%v", gotTorrent, err)
	}

	// 6.5 POST /api/v1/torrent/retry 支持按自增整数主键 (?id=) 精准重试
	retryURL := "/api/v1/torrent/retry?id=" + strconv.Itoa(int(gotTorrent.ID))
	rec = env.doJSON(http.MethodPost, retryURL, cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /torrent/retry = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(env.prog.retriedLinks) != 1 || env.prog.retriedLinks[0] != "https://mikanani.me/Download/makeine_02_720p.torrent" {
		t.Fatalf("retriedLinks = %v", env.prog.retriedLinks)
	}

	// 7. POST /api/v1/torrent/delete 先取消在途任务再删除种子记录
	deleteURL := "/api/v1/torrent/delete?url=" + url.QueryEscape("https://mikanani.me/Download/makeine_02_720p.torrent")
	rec = env.doJSON(http.MethodPost, deleteURL, cookie, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /torrent/delete = %d, body=%s", rec.Code, rec.Body.String())
	}
	if _, err := env.db.Torrent.GetByURL(context.Background(), "https://mikanani.me/Download/makeine_02_720p.torrent"); err == nil {
		t.Fatal("torrent should be deleted from db")
	}
	if len(env.prog.canceledLinks) < 2 {
		t.Fatalf("expected CancelTorrent called on disable & delete, got %v", env.prog.canceledLinks)
	}
}
