package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

type rssDTO struct {
	ID            uint       `json:"id"`
	Name          string     `json:"name"`
	URL           string     `json:"url"`
	Source        string     `json:"source,omitempty"`
	Scope         string     `json:"scope,omitempty"`
	Aggregate     bool       `json:"aggregate"`
	Parser        string     `json:"parser"`
	Enabled       bool       `json:"enabled"`
	IncludeFilter string     `json:"include_filter,omitempty"`
	ExcludeFilter string     `json:"exclude_filter,omitempty"`
	LastFetchedAt *time.Time `json:"last_fetched_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

type rssTorrentDTO struct {
	ID         int                 `json:"id"`
	TorrentID  uint                `json:"torrent_id,omitempty"`
	Name       string              `json:"name"`
	URL        string              `json:"url"`
	Homepage   string              `json:"homepage"`
	Subgroup   string              `json:"subgroup,omitempty"`
	Episode    int                 `json:"episode,omitempty"`
	Downloaded bool                `json:"downloaded"`
	Renamed    bool                `json:"renamed"`
	Status     model.TorrentStatus `json:"status,omitempty"`
	ErrorMsg   string              `json:"error_msg,omitempty"`
}

func rssToDTO(feed *model.RSSFeed) rssDTO {
	return rssDTO{
		ID:            feed.ID,
		Name:          feed.Name,
		URL:           feed.URL,
		Source:        feed.Source,
		Scope:         feed.Scope,
		Aggregate:     feed.IsAggregate(),
		Parser:        feed.Parser,
		Enabled:       feed.Enabled,
		IncludeFilter: feed.IncludeFilter,
		ExcludeFilter: feed.ExcludeFilter,
		LastFetchedAt: feed.LastFetchedAt,
		LastError:     feed.LastError,
	}
}

// applyTorrentToDTO 将数据库中的种子状态与解析字段回填到前端列表 DTO。
func applyTorrentToDTO(dto *rssTorrentDTO, t *model.Torrent) {
	if t == nil {
		return
	}
	dto.TorrentID = t.ID
	dto.Subgroup = t.Subgroup
	dto.Episode = t.Episode
	dto.Downloaded = t.IsDownloaded()
	dto.Renamed = t.IsRenamed()
	dto.Status = t.Status
	dto.ErrorMsg = t.ErrorMsg
}

// detectRSSMeta 拉取 RSS 自动识别站点、收敛层级与频道标题；网络拉取失败时按前端提交的 aggregate 标志兜底。
func (s *Server) detectRSSMeta(ctx context.Context, rawURL string, reqAggregate bool) (source, scope, title string) {
	feed, err := s.rssClient.Fetch(ctx, rawURL)
	if err == nil {
		return string(feed.Source), string(feed.Scope), feed.Title
	}
	slog.Warn("[api] 自动识别 RSS 站点与类型失败，按提交参数兜底", "url", rawURL, "error", err)
	if !reqAggregate {
		return "", model.ScopeBangumiSubgroup, ""
	}
	return "", "", ""
}

func (s *Server) handleListRSS(w http.ResponseWriter, r *http.Request) {
	feeds, err := s.db.RSS.List(r.Context())
	if err != nil {
		slog.Error("[api] 获取 RSS 列表失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list RSS", "获取 RSS 列表失败")
		return
	}
	res := make([]rssDTO, 0, len(feeds))
	for _, feed := range feeds {
		res = append(res, rssToDTO(feed))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddRSS(w http.ResponseWriter, r *http.Request) {
	var body rssDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS payload", "RSS 参数格式错误")
		return
	}
	rawURL := strings.TrimSpace(body.URL)
	if rawURL == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}

	if existing, err := s.db.RSS.GetByURL(r.Context(), rawURL); err == nil && existing != nil {
		writeError(w, http.StatusNotAcceptable, "RSS link already exists", "RSS 链接已存在")
		return
	} else if err != nil && !errors.Is(err, apperrors.ErrNotFound) {
		slog.Error("[api] 查询重复 RSS 失败", "url", rawURL, "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to check RSS", "检查 RSS 失败")
		return
	}

	source, scope, feedTitle := s.detectRSSMeta(r.Context(), rawURL, body.Aggregate)
	item := &model.RSSFeed{
		Name:          cmp.Or(strings.TrimSpace(body.Name), feedTitle, rawURL),
		URL:           rawURL,
		Source:        source,
		Scope:         scope,
		Parser:        cmp.Or(strings.TrimSpace(body.Parser), "tmdb"),
		IncludeFilter: body.IncludeFilter,
		ExcludeFilter: body.ExcludeFilter,
		Enabled:       true,
	}
	if err := s.db.RSS.Create(r.Context(), item); err != nil {
		slog.Error("[api] 创建 RSS 失败", "url", rawURL, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to add RSS", "添加 RSS 失败")
		return
	}
	writeSuccess(w, "RSS added successfully.", "RSS 添加成功。")
}

func (s *Server) handleUpdateRSS(w http.ResponseWriter, r *http.Request) {
	id, err := parseUintPathValue(r, "rss_id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID", "无效的 RSS ID")
		return
	}
	existing, err := s.db.RSS.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "RSS not found", "RSS 不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load RSS", "查询 RSS 失败")
		return
	}

	var body rssDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS payload", "RSS 参数格式错误")
		return
	}
	newURL := strings.TrimSpace(body.URL)
	if newURL == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}

	urlChanged := existing.URL != newURL
	existing.Name = strings.TrimSpace(body.Name)
	existing.URL = newURL
	if urlChanged {
		existing.Source, existing.Scope, _ = s.detectRSSMeta(r.Context(), newURL, body.Aggregate)
	} else if existing.Source == "" {
		if body.Aggregate {
			existing.Scope = ""
		} else {
			existing.Scope = model.ScopeBangumiSubgroup
		}
	}
	if p := strings.TrimSpace(body.Parser); p != "" {
		existing.Parser = p
	}
	existing.Enabled = body.Enabled
	existing.IncludeFilter = body.IncludeFilter
	existing.ExcludeFilter = body.ExcludeFilter

	if err := s.db.RSS.Update(r.Context(), existing); err != nil {
		slog.Error("[api] 更新 RSS 失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to update RSS", "更新 RSS 失败")
		return
	}
	writeSuccess(w, "RSS updated successfully.", "RSS 更新成功。")
}

func (s *Server) handleDeleteRSS(w http.ResponseWriter, r *http.Request) {
	id, err := parseUintPathValue(r, "rss_id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID", "无效的 RSS ID")
		return
	}
	if err := s.db.RSS.Delete(r.Context(), id); err != nil {
		slog.Error("[api] 删除 RSS 失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete RSS", "删除 RSS 失败")
		return
	}
	writeSuccess(w, "RSS deleted successfully.", "RSS 删除成功。")
}

func (s *Server) handleDeleteRSSMany(w http.ResponseWriter, r *http.Request) {
	var ids []uint
	if err := decodeJSON(r, &ids); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID list", "RSS ID 列表格式错误")
		return
	}
	if err := s.db.RSS.DeleteMany(r.Context(), ids); err != nil {
		slog.Error("[api] 批量删除 RSS 失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete RSS items", "批量删除 RSS 失败")
		return
	}
	writeSuccess(w, "RSS items deleted successfully.", "RSS 批量删除成功。")
}

func (s *Server) handleDisableRSS(w http.ResponseWriter, r *http.Request) {
	id, err := parseUintPathValue(r, "rss_id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID", "无效的 RSS ID")
		return
	}
	if err := s.db.RSS.SetEnabled(r.Context(), id, false); err != nil {
		slog.Error("[api] 禁用 RSS 失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to disable RSS", "禁用 RSS 失败")
		return
	}
	writeSuccess(w, "RSS disabled successfully.", "RSS 已禁用。")
}

func (s *Server) handleDisableRSSMany(w http.ResponseWriter, r *http.Request) {
	var ids []uint
	if err := decodeJSON(r, &ids); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID list", "RSS ID 列表格式错误")
		return
	}
	if err := s.db.RSS.SetEnabledMany(r.Context(), ids, false); err != nil {
		slog.Error("[api] 批量禁用 RSS 失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to disable RSS items", "批量禁用 RSS 失败")
		return
	}
	writeSuccess(w, "RSS items disabled successfully.", "RSS 批量禁用成功。")
}

func (s *Server) handleEnableRSSMany(w http.ResponseWriter, r *http.Request) {
	var ids []uint
	if err := decodeJSON(r, &ids); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID list", "RSS ID 列表格式错误")
		return
	}
	if err := s.db.RSS.SetEnabledMany(r.Context(), ids, true); err != nil {
		slog.Error("[api] 批量启用 RSS 失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to enable RSS items", "批量启用 RSS 失败")
		return
	}
	writeSuccess(w, "RSS items enabled successfully.", "RSS 批量启用成功。")
}

func (s *Server) handleRefreshAllRSS(w http.ResponseWriter, r *http.Request) {
	if err := s.program.RefreshAllRSS(r.Context()); err != nil {
		slog.Error("[api] 刷新全部 RSS 失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to refresh RSS", "刷新 RSS 失败")
		return
	}
	writeSuccess(w, "All RSS refreshed.", "全部 RSS 刷新完成。")
}

func (s *Server) handleRefreshRSS(w http.ResponseWriter, r *http.Request) {
	id, err := parseUintPathValue(r, "rss_id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID", "无效的 RSS ID")
		return
	}
	feed, err := s.db.RSS.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "RSS not found", "RSS 不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load RSS", "查询 RSS 失败")
		return
	}
	if err := s.program.RefreshRSS(r.Context(), feed); err != nil {
		slog.Error("[api] 刷新单个 RSS 失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to refresh RSS", "刷新 RSS 失败")
		return
	}
	writeSuccess(w, "RSS refreshed.", "RSS 刷新完成。")
}

func (s *Server) handleGetRSSTorrents(w http.ResponseWriter, r *http.Request) {
	id, err := parseUintPathValue(r, "rss_id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid RSS ID", "无效的 RSS ID")
		return
	}
	item, err := s.db.RSS.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "RSS not found", "RSS 不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load RSS", "查询 RSS 失败")
		return
	}

	feed, err := s.rssClient.Fetch(r.Context(), item.URL)
	if err != nil {
		slog.Error("[api] 获取 RSS 种子列表失败", "id", id, "url", item.URL, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to fetch RSS torrents", "获取 RSS 种子列表失败")
		return
	}

	links := make([]string, 0, len(feed.Items))
	for _, it := range feed.Items {
		if it.TorrentURL != "" {
			links = append(links, it.TorrentURL)
		}
	}
	existingByLink, err := s.db.Torrent.FindByLinks(r.Context(), links)
	if err != nil {
		slog.Error("[api] 批量查询 RSS 种子入库状态失败", "id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to query torrents", "查询种子状态失败")
		return
	}

	res := make([]rssTorrentDTO, 0, len(feed.Items))
	for i, it := range feed.Items {
		dto := rssTorrentDTO{
			ID:       i + 1,
			Name:     it.Title,
			URL:      it.TorrentURL,
			Homepage: mikanHomepage(it),
		}
		applyTorrentToDTO(&dto, existingByLink[it.TorrentURL])
		res = append(res, dto)
	}
	writeJSON(w, http.StatusOK, res)
}
