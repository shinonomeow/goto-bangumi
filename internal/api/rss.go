package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

type rssDTO struct {
	ID            uint   `json:"id"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	Source        string `json:"source,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Aggregate     bool   `json:"aggregate"`
	Parser        string `json:"parser"`
	Enabled       bool   `json:"enabled"`
	IncludeFilter string `json:"include_filter,omitempty"`
	ExcludeFilter string `json:"exclude_filter,omitempty"`
}

type rssTorrentDTO struct {
	ID         int                 `json:"id"`
	Name       string              `json:"name"`
	URL        string              `json:"url"`
	Homepage   string              `json:"homepage"`
	Downloaded bool                `json:"downloaded"`
	Renamed    bool                `json:"renamed"`
	Status     model.TorrentStatus `json:"status,omitempty"`
	ErrorMsg   string              `json:"error_msg,omitempty"`
}

func rssToDTO(item *model.RSSItem) rssDTO {
	return rssDTO{
		ID:            item.ID,
		Name:          item.Name,
		URL:           item.Link,
		Source:        item.Source,
		Scope:         item.Scope,
		Aggregate:     item.Aggregate,
		Parser:        item.Parse,
		Enabled:       item.Enabled,
		IncludeFilter: item.IncludeFilter,
		ExcludeFilter: item.ExcludeFilter,
	}
}

func (s *Server) handleListRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	items, err := s.db.RSS.List(r.Context())
	if err != nil {
		slog.Error("[api] 获取 RSS 列表失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list RSS", "获取 RSS 列表失败")
		return
	}
	res := make([]rssDTO, 0, len(items))
	for _, item := range items {
		res = append(res, rssToDTO(item))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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

	if existing, err := s.db.RSS.GetByURL(r.Context(), link); err == nil && existing != nil {
		writeError(w, http.StatusNotAcceptable, "RSS link already exists", "RSS 链接已存在")
		return
	} else if err != nil && !errors.Is(err, apperrors.ErrNotFound) {
		slog.Error("[api] 查询重复 RSS 失败", "url", link, "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to check RSS", "检查 RSS 失败")
		return
	}

	name := strings.TrimSpace(body.Name)
	aggregate := body.Aggregate
	var source, scope string
	if feed, err := s.rssClient.Fetch(r.Context(), link); err == nil {
		source = string(feed.Source)
		scope = string(feed.Scope)
		aggregate = feed.Scope.IsAggregate()
		if name == "" && feed.Title != "" {
			name = feed.Title
		}
	} else {
		slog.Warn("[api] 添加 RSS 时自动识别站点与类型失败，按提交参数保存", "url", link, "error", err)
	}
	if name == "" {
		name = link
	}
	parserName := strings.TrimSpace(body.Parser)
	if parserName == "" {
		parserName = "tmdb"
	}

	item := &model.RSSItem{
		Name:          name,
		Link:          link,
		Source:        source,
		Scope:         scope,
		Aggregate:     aggregate,
		Parse:         parserName,
		IncludeFilter: body.IncludeFilter,
		ExcludeFilter: body.ExcludeFilter,
		Enabled:       true,
	}
	if err := s.db.RSS.Create(r.Context(), item); err != nil {
		slog.Error("[api] 创建 RSS 失败", "url", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to add RSS", "添加 RSS 失败")
		return
	}
	writeSuccess(w, "RSS added successfully.", "RSS 添加成功。")
}

func (s *Server) handleUpdateRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	newLink := strings.TrimSpace(body.URL)
	if newLink == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}

	urlChanged := existing.Link != newLink
	existing.Name = strings.TrimSpace(body.Name)
	existing.Link = newLink
	existing.Aggregate = body.Aggregate
	if urlChanged {
		if feed, err := s.rssClient.Fetch(r.Context(), newLink); err == nil {
			existing.Source = string(feed.Source)
			existing.Scope = string(feed.Scope)
			existing.Aggregate = feed.Scope.IsAggregate()
		} else {
			slog.Warn("[api] 更新 RSS 链接时重新识别站点与类型失败", "id", id, "url", newLink, "error", err)
			existing.Source = ""
			existing.Scope = ""
		}
	}
	existing.Parse = strings.TrimSpace(body.Parser)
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
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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
	if s.program == nil {
		writeError(w, http.StatusNotAcceptable, "Program manager not available", "后台程序管理器未初始化")
		return
	}
	if err := s.program.RefreshAllRSS(r.Context()); err != nil {
		slog.Error("[api] 刷新全部 RSS 失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to refresh RSS", "刷新 RSS 失败")
		return
	}
	writeSuccess(w, "All RSS refreshed.", "全部 RSS 刷新完成。")
}

func (s *Server) handleRefreshRSS(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.program == nil {
		writeError(w, http.StatusNotAcceptable, "Service not available", "后台服务未初始化")
		return
	}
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
	if err := s.program.RefreshRSS(r.Context(), item); err != nil {
		slog.Error("[api] 刷新单个 RSS 失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to refresh RSS", "刷新 RSS 失败")
		return
	}
	writeSuccess(w, "RSS refreshed.", "RSS 刷新完成。")
}

func (s *Server) handleGetRSSTorrents(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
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

	feed, err := s.rssClient.Fetch(r.Context(), item.Link)
	if err != nil {
		slog.Error("[api] 获取 RSS 种子列表失败", "id", id, "url", item.Link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to fetch RSS torrents", "获取 RSS 种子列表失败")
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
		if existing, err := s.db.Torrent.GetByURL(r.Context(), it.TorrentURL); err == nil && existing != nil {
			dto.Downloaded = existing.IsDownloaded()
			dto.Renamed = existing.IsRenamed()
			dto.Status = existing.Status
			dto.ErrorMsg = existing.ErrorMsg
		}
		res = append(res, dto)
	}
	writeJSON(w, http.StatusOK, res)
}
