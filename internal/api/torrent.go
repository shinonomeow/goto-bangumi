package api

import (
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
	"goto-bangumi/internal/rss"
)

type subscribeRequest struct {
	Data bangumiDTO `json:"data"`
	RSS  rssDTO     `json:"rss"`
}

func dtoToBangumi(dto bangumiDTO, epsCollect bool) *model.Bangumi {
	season := dto.Season
	if season <= 0 {
		season = 1
	}
	b := &model.Bangumi{
		OfficialTitle: strings.TrimSpace(dto.OfficialTitle),
		Year:          strings.TrimSpace(dto.Year),
		Season:        season,
		RSSLink:       strings.TrimSpace(dto.RSSLink),
		EpsCollect:    epsCollect || dto.EpsCollect,
		Offset:        dto.Offset,
		IncludeFilter: dto.IncludeFilter,
		ExcludeFilter: dto.ExcludeFilter,
		Parse:         "tmdb",
	}
	if strings.HasPrefix(dto.PosterLink, "http://") || strings.HasPrefix(dto.PosterLink, "https://") {
		b.PosterLink = dto.PosterLink
	}
	titleRaw := strings.TrimSpace(dto.TitleRaw)
	if titleRaw == "" {
		titleRaw = b.OfficialTitle
	}
	if titleRaw != "" || dto.GroupName != "" {
		b.EpisodeMetadata = []model.EpisodeMetadata{
			{
				Title:      titleRaw,
				Season:     season,
				SeasonRaw:  dto.SeasonRaw,
				Group:      dto.GroupName,
				Resolution: dto.DPI,
				Source:     dto.Source,
				Sub:        dto.Subtitle,
			},
		}
	}
	return b
}

func mikanHomepage(item rss.Item) string {
	if item.Mikan != nil {
		return item.Mikan.Homepage
	}
	return ""
}

func rssItemToTorrent(item rss.Item) *model.Torrent {
	return &model.Torrent{
		Name:     item.Title,
		Link:     item.TorrentURL,
		Homepage: mikanHomepage(item),
	}
}

// handleAnalysisRSS 解析单个非聚合 RSS，返回预览用的番剧规则。
func (s *Server) handleAnalysisRSS(w http.ResponseWriter, r *http.Request) {
	var body rssDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS payload", "RSS 参数格式错误")
		return
	}
	link := strings.TrimSpace(body.URL)
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}

	feed, err := s.rssClient.Fetch(r.Context(), link)
	if err != nil {
		slog.Error("[api] 解析 RSS 获取种子失败", "url", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to fetch RSS feed", "拉取 RSS 失败")
		return
	}
	if len(feed.Items) == 0 {
		writeError(w, http.StatusNotAcceptable, "No torrents found in RSS", "RSS 中未找到任何种子")
		return
	}

	b, err := s.analyseTorrent(r.Context(), rssItemToTorrent(feed.Items[0]), link)
	if err != nil {
		slog.Error("[api] 解析番剧元数据失败", "url", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to analyse RSS bangumi", "解析番剧信息失败")
		return
	}
	if body.Parser != "" {
		b.Parse = body.Parser
	}
	writeJSON(w, http.StatusOK, bangumiToDTO(b))
}

// handleCollectRSS 旧番收集：保存番剧规则并立即拉取该 RSS 符合过滤条件的全部新种子推送下载。
func (s *Server) handleCollectRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.program == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "后台服务未初始化")
		return
	}
	var body bangumiDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi payload", "番剧规则参数格式错误")
		return
	}
	if strings.TrimSpace(body.RSSLink) == "" {
		writeError(w, http.StatusNotAcceptable, "RSS link is required", "RSS 链接不能为空")
		return
	}

	b := dtoToBangumi(body, true)
	if err := s.db.Bangumi.Create(b); err != nil {
		slog.Error("[api] 收集旧番保存番剧失败", "title", b.OfficialTitle, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to save bangumi", "保存番剧规则失败")
		return
	}

	feed, err := s.rssClient.Fetch(r.Context(), b.RSSLink)
	if err != nil {
		slog.Error("[api] 收集旧番获取种子失败", "url", b.RSSLink, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to fetch RSS torrents", "获取 RSS 种子失败")
		return
	}
	torrents := make([]*model.Torrent, 0, len(feed.Items))
	for _, it := range feed.Items {
		torrents = append(torrents, rssItemToTorrent(it))
	}
	newTorrents, err := s.db.Torrent.CheckNew(r.Context(), torrents)
	if err != nil {
		slog.Error("[api] 收集旧番检查新种子失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to check torrents", "检查新种子失败")
		return
	}

	for _, t := range newTorrents {
		if !parser.FilterTorrent(t, b.IncludeFilter, b.ExcludeFilter) {
			continue
		}
		t.BangumiID = b.ID
		t.Bangumi = b
		if err := s.program.SubmitDownload(r.Context(), t, b); err != nil {
			slog.Error("[api] 提交收集下载任务失败", "link", t.Link, "error", err)
			writeError(w, http.StatusNotAcceptable, "Failed to submit download task", "提交下载任务失败")
			return
		}
	}
	writeSuccess(w, "Collection started.", "已开始收集旧番。")
}

// handleSubscribeRSS 新番订阅：保存番剧规则与 RSS 订阅项，并触发一次即时刷新。
func (s *Server) handleSubscribeRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	var body subscribeRequest
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid subscribe payload", "订阅参数格式错误")
		return
	}

	link := strings.TrimSpace(body.RSS.URL)
	if link == "" {
		link = strings.TrimSpace(body.Data.RSSLink)
	}
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}
	body.Data.RSSLink = link

	b := dtoToBangumi(body.Data, false)
	if body.RSS.Parser != "" {
		b.Parse = body.RSS.Parser
	}
	if err := s.db.Bangumi.Create(b); err != nil {
		slog.Error("[api] 订阅新番保存番剧失败", "title", b.OfficialTitle, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to save bangumi", "保存番剧规则失败")
		return
	}

	rssName := strings.TrimSpace(body.RSS.Name)
	if rssName == "" {
		rssName = b.OfficialTitle
	}
	if rssName == "" {
		rssName = link
	}
	parserName := strings.TrimSpace(body.RSS.Parser)
	if parserName == "" {
		parserName = "tmdb"
	}

	rssItem, err := s.db.RSS.GetByURL(r.Context(), link)
	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			slog.Error("[api] 查询 RSS 失败", "url", link, "error", err)
			writeError(w, http.StatusInternalServerError, "Failed to query RSS", "查询 RSS 失败")
			return
		}
		aggregate := body.RSS.Aggregate
		var source, scope string
		if feed, err := s.rssClient.Fetch(r.Context(), link); err == nil {
			source = string(feed.Source)
			scope = string(feed.Scope)
			if feed.Scope != rss.ScopeUnknown {
				aggregate = feed.Scope.IsAggregate()
			}
		} else {
			slog.Warn("[api] 订阅 RSS 时自动识别站点与类型失败", "url", link, "error", err)
		}
		rssItem = &model.RSSItem{
			Name:          rssName,
			Link:          link,
			Source:        source,
			Scope:         scope,
			Aggregate:     aggregate,
			Parse:         parserName,
			IncludeFilter: body.RSS.IncludeFilter,
			ExcludeFilter: body.RSS.ExcludeFilter,
			Enabled:       true,
		}
		if err := s.db.RSS.Create(r.Context(), rssItem); err != nil {
			slog.Error("[api] 保存 RSS 失败", "url", link, "error", err)
			writeError(w, http.StatusNotAcceptable, "Failed to save RSS", "保存 RSS 失败")
			return
		}
	} else if !rssItem.Enabled {
		rssItem.Enabled = true
		_ = s.db.RSS.SetEnabled(r.Context(), rssItem.ID, true)
	}

	if s.program != nil && s.program.IsRunning() {
		if err := s.program.RefreshRSS(r.Context(), rssItem); err != nil {
			slog.Warn("[api] 订阅后立即刷新 RSS 失败", "url", link, "error", err)
		}
	}

	writeSuccess(w, "Subscribed successfully.", "订阅成功。")
}

func parseBangumiIDQuery(r *http.Request) (uint, error) {
	raw := r.URL.Query().Get("_id")
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		return 0, errors.New("invalid _id")
	}
	return uint(v), nil
}

func matchesBangumiName(torrentName string, b *model.Bangumi) bool {
	for _, meta := range b.EpisodeMetadata {
		if meta.Title != "" && strings.Contains(torrentName, meta.Title) {
			return true
		}
	}
	return b.OfficialTitle != "" && strings.Contains(torrentName, b.OfficialTitle)
}

// handleGetAllTorrents 返回指定番剧关联的所有种子（合并数据库记录与 RSS 中尚未入库的匹配种子）。
func (s *Server) handleGetAllTorrents(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	bangumiID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	b, err := s.db.Bangumi.GetByIDUnscoped(r.Context(), bangumiID)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeJSON(w, http.StatusOK, []rssTorrentDTO{})
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load bangumi", "查询番剧失败")
		return
	}

	existing, err := s.db.Torrent.ListByBangumiIDs(r.Context(), []uint{bangumiID})
	if err != nil {
		slog.Error("[api] 查询番剧种子失败", "bangumi_id", bangumiID, "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list torrents", "获取种子列表失败")
		return
	}

	seen := make(map[string]struct{}, len(existing))
	res := make([]rssTorrentDTO, 0, len(existing))
	for _, t := range existing {
		seen[t.Link] = struct{}{}
		res = append(res, rssTorrentDTO{
			Name:       t.Name,
			URL:        t.Link,
			Homepage:   t.Homepage,
			Downloaded: t.IsDownloaded(),
			Renamed:    t.IsRenamed(),
			Status:     t.Status,
			ErrorMsg:   t.ErrorMsg,
		})
	}

	// 若番剧配置了 RSS 链接，顺带拉取一次 RSS 补充尚未入库的同番剧种子
	if b.RSSLink != "" {
		if feed, err := s.rssClient.Fetch(r.Context(), b.RSSLink); err == nil {
			for _, it := range feed.Items {
				if _, ok := seen[it.TorrentURL]; ok {
					continue
				}
				if !matchesBangumiName(it.Title, b) {
					continue
				}
				seen[it.TorrentURL] = struct{}{}
				dto := rssTorrentDTO{
					Name:     it.Title,
					URL:      it.TorrentURL,
					Homepage: mikanHomepage(it),
				}
				if dbTorrent, err := s.db.Torrent.GetByURL(r.Context(), it.TorrentURL); err == nil && dbTorrent != nil {
					dto.Downloaded = dbTorrent.IsDownloaded()
					dto.Renamed = dbTorrent.IsRenamed()
					dto.Status = dbTorrent.Status
					dto.ErrorMsg = dbTorrent.ErrorMsg
				}
				res = append(res, dto)
			}
		} else {
			slog.Debug("[api] 拉取番剧 RSS 补充种子失败，仅返回数据库记录", "bangumi_id", bangumiID, "error", err)
		}
	}

	sort.Slice(res, func(i, j int) bool {
		return res[i].Name > res[j].Name
	})
	for i := range res {
		res[i].ID = i + 1
	}
	writeJSON(w, http.StatusOK, res)
}

// handleDownloadTorrent 手动将指定种子提交给 TaskRunner 执行下载。
func (s *Server) handleDownloadTorrent(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.program == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "后台服务未初始化")
		return
	}
	bangumiID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	b, err := s.db.Bangumi.GetByIDUnscoped(r.Context(), bangumiID)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotAcceptable, "Bangumi not found", "找不到对应的番剧")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load bangumi", "查询番剧失败")
		return
	}

	var body rssTorrentDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid torrent payload", "种子参数格式错误")
		return
	}
	link := strings.TrimSpace(body.URL)
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}

	torrent := &model.Torrent{
		Link:      link,
		Name:      body.Name,
		Homepage:  body.Homepage,
		BangumiID: b.ID,
		Bangumi:   b,
		Status:    model.TorrentPending,
	}
	if err := s.program.SubmitDownload(r.Context(), torrent, b); err != nil {
		slog.Error("[api] 提交手动下载任务失败", "link", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to submit download", "提交下载任务失败")
		return
	}
	writeSuccess(w, "Download task submitted.", "已提交下载任务。")
}

// handleRetryTorrent 按失败阶段精准重试指定种子。
func (s *Server) handleRetryTorrent(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "后台服务未初始化")
		return
	}
	link := strings.TrimSpace(r.URL.Query().Get("url"))
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}
	if err := s.program.RetryTorrent(r.Context(), link); err != nil {
		slog.Error("[api] 重试种子任务失败", "link", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to retry torrent", "重试种子任务失败")
		return
	}
	writeSuccess(w, "Torrent retry submitted.", "已重新提交失败种子。")
}

// handleDeleteTorrent 取消在途任务并删除种子记录（如已推送至下载器则一并从下载器删除）。
func (s *Server) handleDeleteTorrent(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	link := strings.TrimSpace(r.URL.Query().Get("url"))
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}

	existing, err := s.db.Torrent.GetByURL(r.Context(), link)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotAcceptable, "Torrent not found", "找不到该种子记录")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query torrent", "查询种子失败")
		return
	}
	if s.program != nil {
		s.program.CancelTorrent(r.Context(), link)
	}
	if existing.DownloadUID != "" && s.program != nil {
		if err := s.program.DeleteDownloads(r.Context(), []string{existing.DownloadUID}); err != nil {
			slog.Warn("[api] 从下载器删除种子失败，仍继续删除数据库记录", "duid", existing.DownloadUID, "error", err)
		}
	}
	if err := s.db.Torrent.DeleteByURL(r.Context(), link); err != nil {
		slog.Error("[api] 删除种子记录失败", "link", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete torrent", "删除种子失败")
		return
	}
	writeSuccess(w, "Torrent deleted.", "种子已删除。")
}

// handleDisableTorrent 取消在途任务并将指定种子标记为 disabled，跳过后续自动下载。
func (s *Server) handleDisableTorrent(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	bangumiID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	link := strings.TrimSpace(r.URL.Query().Get("url"))
	name := r.URL.Query().Get("name")
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}

	if s.program != nil {
		s.program.CancelTorrent(r.Context(), link)
	}

	t, err := s.db.Torrent.GetByURL(r.Context(), link)
	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, "Failed to query torrent", "查询种子失败")
			return
		}
		t = &model.Torrent{
			Link:      link,
			Name:      name,
			BangumiID: bangumiID,
		}
	}
	if t.Name == "" {
		t.Name = name
	}
	t.BangumiID = bangumiID
	t.Status = model.TorrentDisabled
	t.FailedStage = ""
	t.ErrorMsg = ""

	if err := s.db.Torrent.Update(r.Context(), t); err != nil {
		slog.Error("[api] 禁用种子失败", "link", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to disable torrent", "禁用种子失败")
		return
	}
	writeSuccess(w, "Torrent disabled.", "已禁用该种子。")
}
