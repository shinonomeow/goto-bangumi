package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"
)

type subscriptionDTO struct {
	ID            uint   `json:"id"`
	RSSID         *uint  `json:"rss_id,omitempty"`
	RSSLink       string `json:"rss_link,omitempty"`
	Subgroup      string `json:"subgroup"`
	Offset        int    `json:"offset"`
	IncludeFilter string `json:"include_filter"`
	ExcludeFilter string `json:"exclude_filter"`
	SavePath      string `json:"save_path,omitempty"`
	EpsCollect    bool   `json:"eps_collect"`
	Enabled       bool   `json:"enabled"`
}

type bangumiDTO struct {
	ID                 uint              `json:"id"`
	OfficialTitle      string            `json:"official_title"`
	Year               string            `json:"year"`
	Season             int               `json:"season"`
	SeasonRaw          string            `json:"season_raw"`
	TitleRaw           string            `json:"title_raw"`
	GroupName          string            `json:"group_name"`
	DPI                string            `json:"dpi"`
	Source             string            `json:"source"`
	Subtitle           string            `json:"subtitle"`
	EpsCollect         bool              `json:"eps_collect"`
	Offset             int               `json:"offset"`
	IncludeFilter      string            `json:"include_filter"`
	ExcludeFilter      string            `json:"exclude_filter"`
	RSSLink            string            `json:"rss_link"`
	PosterLink         string            `json:"poster_link"`
	RuleName           string            `json:"rule_name"`
	SavePath           string            `json:"save_path"`
	Added              bool              `json:"added"`
	Deleted            bool              `json:"deleted"`
	TotalEpisodes      int               `json:"total_episodes"`
	DownloadedEpisodes int               `json:"downloaded_episodes"`
	AirDate            string            `json:"air_date,omitempty"`
	Weekday            int               `json:"weekday"`
	BroadcastStatus    string            `json:"broadcast_status,omitempty"`
	Subscriptions      []subscriptionDTO `json:"subscriptions,omitempty"`
}

// primarySubscription 返回番剧季关联的首选展示规则（优先第一条启用规则，全部停用时取第一条规则）。
func primarySubscription(subs []model.Subscription) *model.Subscription {
	for i := range subs {
		if subs[i].Enabled {
			return &subs[i]
		}
	}
	if len(subs) > 0 {
		return &subs[0]
	}
	return nil
}

func animeToDTO(a *model.Anime, downloadedEps int) bangumiDTO {
	dto := bangumiDTO{
		ID:                 a.ID,
		OfficialTitle:      a.EffectiveTitle(),
		Year:               a.Year,
		Season:             a.EffectiveSeason(),
		SavePath:           a.SavePath(),
		Added:              true,
		Deleted:            !a.Enabled,
		TotalEpisodes:      a.TotalEpisodes,
		DownloadedEpisodes: downloadedEps,
		AirDate:            a.AirDate,
		Weekday:            a.Weekday,
		BroadcastStatus:    a.BroadcastStatus,
	}

	if poster := a.EffectivePoster(); poster != "" {
		if a.ID > 0 {
			// 已落库番剧统一返回相对路径 posters/<id>，前端 ab-image 会自动映射到 /api/v1/bangumi/posters/<id>
			dto.PosterLink = fmt.Sprintf("posters/%d", a.ID)
		} else {
			// 未落库的解析预览保留原始远程 URL，便于后续 collect/subscribe 提交时保存
			dto.PosterLink = poster
		}
	}

	if len(a.TitleMappings) > 0 {
		dto.TitleRaw = cmp.Or(a.TitleMappings[0].RawTitle, a.TitleMappings[0].NormTitle)
	} else {
		dto.TitleRaw = cmp.Or(a.OriginalTitle, a.Title)
	}

	if len(a.Subscriptions) > 0 {
		subDTOs := make([]subscriptionDTO, 0, len(a.Subscriptions))
		var groups []string
		seenGroup := make(map[string]struct{}, len(a.Subscriptions))

		for i := range a.Subscriptions {
			sub := &a.Subscriptions[i]
			rssLink := ""
			if sub.RSSFeed != nil {
				rssLink = sub.RSSFeed.URL
			}
			subDTOs = append(subDTOs, subscriptionDTO{
				ID:            sub.ID,
				RSSID:         sub.RSSID,
				RSSLink:       rssLink,
				Subgroup:      sub.Subgroup,
				Offset:        sub.Offset,
				IncludeFilter: sub.IncludeFilter,
				ExcludeFilter: sub.ExcludeFilter,
				SavePath:      sub.SavePath,
				EpsCollect:    sub.EpsCollect,
				Enabled:       sub.Enabled,
			})
			if sub.Subgroup != "" && sub.Enabled {
				if _, ok := seenGroup[sub.Subgroup]; !ok {
					seenGroup[sub.Subgroup] = struct{}{}
					groups = append(groups, sub.Subgroup)
				}
			}
		}
		dto.Subscriptions = subDTOs

		primary := primarySubscription(a.Subscriptions)
		if primary != nil {
			dto.GroupName = strings.Join(groups, ", ")
			if dto.GroupName == "" {
				dto.GroupName = primary.Subgroup
			}
			dto.EpsCollect = primary.EpsCollect
			dto.Offset = primary.Offset
			dto.IncludeFilter = primary.IncludeFilter
			dto.ExcludeFilter = primary.ExcludeFilter
			dto.SavePath = primary.EffectiveSavePath(a)
			dto.DPI = primary.Resolution
			dto.Subtitle = primary.Subtitle
			dto.Source = primary.SourceTag
			if primary.RSSFeed != nil {
				dto.RSSLink = primary.RSSFeed.URL
			}
		}
	}

	return dto
}

func (s *Server) handleGetAllBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	list, err := s.db.Anime.List(r.Context())
	if err != nil {
		slog.Error("[api] 获取番剧列表失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list bangumi", "获取番剧列表失败")
		return
	}

	ids := make([]uint, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	epCounts, err := s.db.Episode.CountDownloadedByAnimeIDs(r.Context(), ids)
	if err != nil {
		slog.Warn("[api] 统计番剧已下载集数失败", "error", err)
	}

	res := make([]bangumiDTO, 0, len(list))
	for _, a := range list {
		res = append(res, animeToDTO(a, epCounts[a.ID]))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	a, err := s.db.Anime.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Bangumi not found", "番剧不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to get bangumi", "获取番剧失败")
		return
	}
	epCounts, _ := s.db.Episode.CountDownloadedByAnimeIDs(r.Context(), []uint{id})
	writeJSON(w, http.StatusOK, animeToDTO(a, epCounts[id]))
}

func (s *Server) handleUpdateBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	existing, err := s.db.Anime.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Bangumi not found", "番剧不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load bangumi", "查询番剧失败")
		return
	}

	var body bangumiDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi payload", "番剧规则参数格式错误")
		return
	}

	// 用户手改标题与海报写入 Custom* 覆盖层，保护后续元数据同步不冲掉用户编辑
	if newTitle := strings.TrimSpace(body.OfficialTitle); newTitle != "" {
		if existing.Title == "" {
			existing.Title = newTitle
		} else if newTitle == existing.Title {
			existing.CustomTitle = ""
		} else {
			existing.CustomTitle = newTitle
		}
	}
	existing.Year = strings.TrimSpace(body.Year)
	if body.Season > 0 {
		existing.Season = body.Season
	}
	// 避免将前端回传的 posters/<id> 覆盖掉真实远程海报地址
	if strings.HasPrefix(body.PosterLink, "http://") || strings.HasPrefix(body.PosterLink, "https://") {
		if existing.PosterURL == "" {
			existing.PosterURL = body.PosterLink
		} else if body.PosterLink == existing.PosterURL {
			existing.CustomPoster = ""
		} else {
			existing.CustomPoster = body.PosterLink
		}
	}

	if err := s.db.Anime.Update(r.Context(), existing); err != nil {
		slog.Error("[api] 更新番剧档案失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to update bangumi", "更新番剧规则失败")
		return
	}

	// 更新关联的追番规则（支持多条规则批量更新，也兼容旧前端单规则平铺字段并联动重算种子集数）
	if err := s.updateAnimeSubscriptions(r.Context(), existing, body); err != nil {
		slog.Error("[api] 更新番剧订阅规则失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to update subscription", "更新追番规则失败")
		return
	}

	writeSuccess(w, "Bangumi rule updated.", "番剧规则已更新。")
}

func (s *Server) updateAnimeSubscriptions(ctx context.Context, anime *model.Anime, body bangumiDTO) error {
	var rssID *uint
	if link := strings.TrimSpace(body.RSSLink); link != "" {
		if feed, err := s.db.RSS.GetByURL(ctx, link); err == nil && feed != nil {
			rssID = model.UintPtr(feed.ID)
		}
	}

	oldPrimary := primarySubscription(anime.Subscriptions)
	topChanged := oldPrimary != nil && (body.Offset != oldPrimary.Offset ||
		body.IncludeFilter != oldPrimary.IncludeFilter ||
		body.ExcludeFilter != oldPrimary.ExcludeFilter ||
		body.EpsCollect != oldPrimary.EpsCollect)

	if len(body.Subscriptions) > 0 {
		for _, item := range body.Subscriptions {
			if item.ID == 0 {
				continue
			}
			sub, err := s.db.Subscription.GetByID(ctx, item.ID)
			if err != nil || sub.AnimeID != anime.ID {
				continue
			}
			// 兼容仅修改顶层字段并原样回传 subscriptions 数组的现有前端请求
			if oldPrimary != nil && item.ID == oldPrimary.ID && topChanged &&
				item.Offset == oldPrimary.Offset &&
				item.IncludeFilter == oldPrimary.IncludeFilter &&
				item.ExcludeFilter == oldPrimary.ExcludeFilter &&
				item.EpsCollect == oldPrimary.EpsCollect {
				sub.Offset = body.Offset
				sub.IncludeFilter = body.IncludeFilter
				sub.ExcludeFilter = body.ExcludeFilter
				sub.EpsCollect = body.EpsCollect
				if rssID != nil {
					sub.RSSID = rssID
				}
				if sp := strings.TrimSpace(body.SavePath); sp != "" && sp != anime.SavePath() {
					sub.SavePath = sp
				}
			} else {
				sub.Offset = item.Offset
				sub.IncludeFilter = item.IncludeFilter
				sub.ExcludeFilter = item.ExcludeFilter
				sub.EpsCollect = item.EpsCollect
				sub.Enabled = item.Enabled
				if item.SavePath != anime.SavePath() {
					sub.SavePath = strings.TrimSpace(item.SavePath)
				}
			}
			if err := s.db.Subscription.Update(ctx, sub); err != nil {
				return err
			}
		}
		return nil
	}

	primary := primarySubscription(anime.Subscriptions)
	if primary == nil {
		sub := &model.Subscription{
			AnimeID:       anime.ID,
			RSSID:         rssID,
			Subgroup:      strings.TrimSpace(body.GroupName),
			Offset:        body.Offset,
			IncludeFilter: body.IncludeFilter,
			ExcludeFilter: body.ExcludeFilter,
			EpsCollect:    body.EpsCollect,
			Enabled:       true,
		}
		if sp := strings.TrimSpace(body.SavePath); sp != "" && sp != anime.SavePath() {
			sub.SavePath = sp
		}
		_, _, err := s.db.Subscription.GetOrCreate(ctx, sub)
		return err
	}

	primary.Offset = body.Offset
	primary.EpsCollect = body.EpsCollect
	primary.IncludeFilter = body.IncludeFilter
	primary.ExcludeFilter = body.ExcludeFilter
	if rssID != nil {
		primary.RSSID = rssID
	}
	if sp := strings.TrimSpace(body.SavePath); sp != "" && sp != anime.SavePath() {
		primary.SavePath = sp
	}
	return s.db.Subscription.Update(ctx, primary)
}

func (s *Server) deleteAnimeFilesIfRequested(ctx context.Context, r *http.Request, ids []uint) error {
	if r.URL.Query().Get("file") != "true" || len(ids) == 0 {
		return nil
	}
	torrents, err := s.db.Torrent.ListByAnimeIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("list torrents for anime: %w", err)
	}
	hashes := make([]string, 0, len(torrents))
	for _, t := range torrents {
		if t.DownloadUID != "" {
			hashes = append(hashes, t.DownloadUID)
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	if s.program == nil {
		return errors.New("program manager not available")
	}
	return s.program.DeleteDownloads(ctx, hashes)
}

func (s *Server) handleDeleteBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	if s.program != nil {
		s.program.CancelAnimeTorrents(r.Context(), []uint{id})
	}
	if err := s.deleteAnimeFilesIfRequested(r.Context(), r, []uint{id}); err != nil {
		slog.Error("[api] 删除番剧关联下载文件失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi files", "删除关联文件失败")
		return
	}
	if err := s.db.Anime.Delete(r.Context(), id); err != nil {
		slog.Error("[api] 删除番剧规则失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi", "删除番剧规则失败")
		return
	}
	writeSuccess(w, "Bangumi deleted.", "番剧规则已删除。")
}

func (s *Server) handleDeleteBangumiMany(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	var ids []uint
	if err := decodeJSON(r, &ids); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID list", "番剧 ID 列表格式错误")
		return
	}
	if s.program != nil {
		s.program.CancelAnimeTorrents(r.Context(), ids)
	}
	if err := s.deleteAnimeFilesIfRequested(r.Context(), r, ids); err != nil {
		slog.Error("[api] 批量删除番剧关联下载文件失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi files", "删除关联文件失败")
		return
	}
	if err := s.db.Anime.Delete(r.Context(), ids...); err != nil {
		slog.Error("[api] 批量删除番剧规则失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi rules", "批量删除番剧规则失败")
		return
	}
	writeSuccess(w, "Bangumi rules deleted.", "番剧规则已批量删除。")
}

func (s *Server) handleDisableBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	if s.program != nil {
		s.program.CancelAnimeTorrents(r.Context(), []uint{id})
	}
	if err := s.deleteAnimeFilesIfRequested(r.Context(), r, []uint{id}); err != nil {
		slog.Error("[api] 禁用番剧时删除关联文件失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi files", "删除关联文件失败")
		return
	}
	if err := s.db.Anime.SetEnabled(r.Context(), false, id); err != nil {
		slog.Error("[api] 禁用番剧规则失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to disable bangumi", "禁用番剧规则失败")
		return
	}
	writeSuccess(w, "Bangumi disabled.", "番剧规则已禁用。")
}

func (s *Server) handleDisableBangumiMany(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	var ids []uint
	if err := decodeJSON(r, &ids); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID list", "番剧 ID 列表格式错误")
		return
	}
	if s.program != nil {
		s.program.CancelAnimeTorrents(r.Context(), ids)
	}
	if err := s.deleteAnimeFilesIfRequested(r.Context(), r, ids); err != nil {
		slog.Error("[api] 批量禁用番剧时删除关联文件失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to delete bangumi files", "删除关联文件失败")
		return
	}
	if err := s.db.Anime.SetEnabled(r.Context(), false, ids...); err != nil {
		slog.Error("[api] 批量禁用番剧规则失败", "ids", ids, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to disable bangumi rules", "批量禁用番剧规则失败")
		return
	}
	writeSuccess(w, "Bangumi rules disabled.", "番剧规则已批量禁用。")
}

func (s *Server) handleEnableBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	if err := s.db.Anime.SetEnabled(r.Context(), true, id); err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Bangumi not found", "番剧不存在")
			return
		}
		slog.Error("[api] 启用番剧规则失败", "id", id, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to enable bangumi", "启用番剧规则失败")
		return
	}
	writeSuccess(w, "Bangumi enabled.", "番剧规则已启用。")
}

func (s *Server) handleResetAllBangumi(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	if err := s.db.Anime.ResetAll(r.Context()); err != nil {
		slog.Error("[api] 重置所有番剧规则失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to reset bangumi rules", "重置番剧规则失败")
		return
	}
	writeSuccess(w, "All bangumi rules reset.", "所有番剧规则已重置。")
}

func (s *Server) handleGetPoster(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.posterStore == nil {
		http.NotFound(w, r)
		return
	}
	id, err := parseUintPathValue(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.db.Anime.GetByID(r.Context(), id)
	if err != nil || a.EffectivePoster() == "" {
		http.NotFound(w, r)
		return
	}
	posterURL := a.EffectivePoster()
	data, err := s.posterStore.Load(r.Context(), posterURL)
	if err != nil {
		slog.Warn("[api] 加载番剧海报失败", "id", id, "url", posterURL, "error", err)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleRefreshPosters(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.posterStore == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "海报服务未初始化")
		return
	}
	list, err := s.db.Anime.ListActive(r.Context())
	if err != nil {
		slog.Error("[api] 查询番剧列表失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list bangumi", "获取番剧列表失败")
		return
	}

	for _, a := range list {
		if err := r.Context().Err(); err != nil {
			writeError(w, http.StatusNotAcceptable, "Poster refresh canceled", "刷新海报已取消")
			return
		}
		if a.EffectivePoster() == "" && len(a.Sources) > 0 {
			a.ApplySources(a.Sources, a.Title, a.Season, a.Year)
			if a.PosterURL != "" {
				if err := s.db.Anime.Update(r.Context(), a); err != nil {
					slog.Warn("[api] 回填番剧海报链接失败", "id", a.ID, "error", err)
				}
			}
		}
		posterURL := a.EffectivePoster()
		if posterURL == "" {
			continue
		}
		if _, err := s.posterStore.Load(r.Context(), posterURL); err != nil {
			slog.Warn("[api] 刷新缓存海报失败", "id", a.ID, "url", posterURL, "error", err)
		}
	}
	writeSuccess(w, "Posters refreshed.", "海报刷新完成。")
}
