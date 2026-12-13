package api

import (
	"cmp"
	"context"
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

func mikanHomepage(item rss.Item) string {
	if item.Mikan != nil {
		return item.Mikan.Homepage
	}
	return ""
}

func analyseInputFromRSSItem(item rss.Item) parser.AnalyseInput {
	in := parser.AnalyseInput{
		Name:     item.Title,
		Homepage: mikanHomepage(item),
	}
	if item.AniBT != nil {
		in.BgmID = item.AniBT.BgmID
		in.AnimeTitle = item.AniBT.AnimeTitle
		in.Subgroup = item.AniBT.GroupName
	}
	return in
}

func rssItemToTorrent(item rss.Item, anime *model.Anime, sub *model.Subscription, rssID *uint) *model.Torrent {
	meta := parser.ParseTitle(item.Title)
	offset := 0
	var subID *uint
	if sub != nil {
		offset = sub.Offset
		subID = model.UintPtr(sub.ID)
	}
	var animeID *uint
	if anime != nil && anime.ID > 0 {
		animeID = model.UintPtr(anime.ID)
	}

	rawEp := meta.Episode
	stdEp := 0
	var epEnd *int
	if meta.Collection {
		if meta.EpisodeStart > 0 {
			rawEp = meta.EpisodeStart
			stdEp = max(meta.EpisodeStart+offset, 0)
		}
		if meta.EpisodeEnd > 0 {
			end := max(meta.EpisodeEnd+offset, 0)
			epEnd = &end
		}
	} else if meta.Episode > 0 {
		stdEp = max(meta.Episode+offset, 0)
	}

	return &model.Torrent{
		Link:           item.TorrentURL,
		AnimeID:        animeID,
		SubscriptionID: subID,
		RSSID:          rssID,
		Name:           item.Title,
		Homepage:       mikanHomepage(item),
		Subgroup:       meta.Group,
		Resolution:     meta.Resolution,
		RawEpisode:     rawEp,
		Episode:        stdEp,
		EpisodeEnd:     epEnd,
		IsSpecial:      meta.Point5,
		Version:        meta.EffectiveVersion(),
		Status:         model.TorrentPending,
		Anime:          anime,
		Subscription:   sub,
	}
}

// saveAnimeAndSubscriptionFromDTO 将前端提交的番剧规则 DTO 持久化为 Anime + TitleMapping + Subscription。
func (s *Server) saveAnimeAndSubscriptionFromDTO(
	ctx context.Context,
	dto bangumiDTO,
	rssID *uint,
	epsCollect bool,
) (*model.Anime, *model.Subscription, error) {
	season := dto.Season
	if season <= 0 {
		season = 1
	}
	title := strings.TrimSpace(dto.OfficialTitle)
	group := strings.TrimSpace(dto.GroupName)
	titleRaw := cmp.Or(strings.TrimSpace(dto.TitleRaw), title)

	anime := &model.Anime{
		Title:   title,
		Year:    strings.TrimSpace(dto.Year),
		Season:  season,
		Weekday: model.WeekdayUnknown,
		Enabled: true,
	}
	if strings.HasPrefix(dto.PosterLink, "http://") || strings.HasPrefix(dto.PosterLink, "https://") {
		anime.PosterURL = dto.PosterLink
	}
	if norm := parser.NormalizeTitle(titleRaw); norm != "" {
		anime.TitleMappings = append(anime.TitleMappings, model.TitleMapping{
			NormTitle: norm,
			RawTitle:  titleRaw,
			Season:    season,
			Subgroup:  group,
		})
	}
	if normOfficial := parser.NormalizeTitle(title); normOfficial != "" && normOfficial != parser.NormalizeTitle(titleRaw) {
		anime.TitleMappings = append(anime.TitleMappings, model.TitleMapping{
			NormTitle: normOfficial,
			RawTitle:  title,
			Season:    season,
			Subgroup:  group,
		})
	}

	savedAnime, err := s.db.Anime.CreateOrMerge(ctx, anime)
	if err != nil {
		return nil, nil, err
	}

	subCandidate := &model.Subscription{
		AnimeID:       savedAnime.ID,
		RSSID:         rssID,
		Subgroup:      group,
		Offset:        dto.Offset,
		IncludeFilter: dto.IncludeFilter,
		ExcludeFilter: dto.ExcludeFilter,
		EpsCollect:    epsCollect || dto.EpsCollect,
		Enabled:       true,
		Resolution:    dto.DPI,
		Subtitle:      dto.Subtitle,
		SourceTag:     dto.Source,
	}
	if sp := strings.TrimSpace(dto.SavePath); sp != "" && sp != savedAnime.SavePath() {
		subCandidate.SavePath = sp
	}

	sub, created, err := s.db.Subscription.GetOrCreate(ctx, subCandidate)
	if err != nil {
		return nil, nil, err
	}
	if !created {
		// 用户显式通过收集/订阅弹窗提交的参数应覆盖既有同组规则
		sub.Offset = subCandidate.Offset
		sub.IncludeFilter = subCandidate.IncludeFilter
		sub.ExcludeFilter = subCandidate.ExcludeFilter
		sub.EpsCollect = subCandidate.EpsCollect
		sub.Enabled = true
		if rssID != nil {
			sub.RSSID = rssID
		}
		if subCandidate.SavePath != "" {
			sub.SavePath = subCandidate.SavePath
		}
		if err := s.db.Subscription.Update(ctx, sub); err != nil {
			return nil, nil, err
		}
	}
	return savedAnime, sub, nil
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

	res, err := s.analyseTorrent(r.Context(), analyseInputFromRSSItem(feed.Items[0]))
	if err != nil || res == nil || res.Anime == nil {
		slog.Error("[api] 解析番剧元数据失败", "url", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to analyse RSS bangumi", "解析番剧信息失败")
		return
	}

	preview := animeToDTO(res.Anime, 0)
	preview.RSSLink = link
	preview.IncludeFilter = res.IncludeFilter
	preview.ExcludeFilter = res.ExcludeFilter
	if res.Meta != nil {
		preview.TitleRaw = cmp.Or(res.Meta.Title, preview.OfficialTitle)
		preview.SeasonRaw = res.Meta.SeasonRaw
		preview.GroupName = res.Meta.Group
		preview.DPI = res.Meta.Resolution
		preview.Source = res.Meta.Source
		preview.Subtitle = res.Meta.Sub
	}
	writeJSON(w, http.StatusOK, preview)
}

// handleCollectRSS 旧番收集：保存番剧与规则并立即拉取该 RSS 符合过滤条件的全部新种子推送下载。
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
	rssLink := strings.TrimSpace(body.RSSLink)
	if rssLink == "" {
		writeError(w, http.StatusNotAcceptable, "RSS link is required", "RSS 链接不能为空")
		return
	}

	var rssID *uint
	if existingFeed, err := s.db.RSS.GetByURL(r.Context(), rssLink); err == nil && existingFeed != nil {
		rssID = model.UintPtr(existingFeed.ID)
	}

	anime, sub, err := s.saveAnimeAndSubscriptionFromDTO(r.Context(), body, rssID, true)
	if err != nil {
		slog.Error("[api] 收集旧番保存番剧失败", "title", body.OfficialTitle, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to save bangumi", "保存番剧规则失败")
		return
	}

	feed, err := s.rssClient.Fetch(r.Context(), rssLink)
	if err != nil {
		slog.Error("[api] 收集旧番获取种子失败", "url", rssLink, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to fetch RSS torrents", "获取 RSS 种子失败")
		return
	}
	candidates := make([]*model.Torrent, 0, len(feed.Items))
	for _, it := range feed.Items {
		candidates = append(candidates, rssItemToTorrent(it, anime, sub, rssID))
	}
	newTorrents, err := s.db.Torrent.CheckNew(r.Context(), candidates)
	if err != nil {
		slog.Error("[api] 收集旧番检查新种子失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to check torrents", "检查新种子失败")
		return
	}

	for _, t := range newTorrents {
		if !parser.FilterTorrent(t, sub.IncludeFilter, sub.ExcludeFilter) {
			continue
		}
		if err := s.program.SubmitDownload(r.Context(), t, anime); err != nil {
			slog.Error("[api] 提交收集下载任务失败", "link", t.Link, "error", err)
			writeError(w, http.StatusNotAcceptable, "Failed to submit download task", "提交下载任务失败")
			return
		}
	}
	writeSuccess(w, "Collection started.", "已开始收集旧番。")
}

// handleSubscribeRSS 新番订阅：保存 RSS 订阅源、番剧档案与追番规则，并触发一次即时刷新。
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

	link := cmp.Or(strings.TrimSpace(body.RSS.URL), strings.TrimSpace(body.Data.RSSLink))
	if link == "" {
		writeError(w, http.StatusNotAcceptable, "RSS URL is required", "RSS 链接不能为空")
		return
	}
	body.Data.RSSLink = link

	rssName := cmp.Or(strings.TrimSpace(body.RSS.Name), strings.TrimSpace(body.Data.OfficialTitle), link)
	parserName := cmp.Or(strings.TrimSpace(body.RSS.Parser), "tmdb")

	rssFeed, err := s.db.RSS.GetByURL(r.Context(), link)
	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			slog.Error("[api] 查询 RSS 失败", "url", link, "error", err)
			writeError(w, http.StatusInternalServerError, "Failed to query RSS", "查询 RSS 失败")
			return
		}
		var source, scope string
		if feed, err := s.rssClient.Fetch(r.Context(), link); err == nil {
			source = string(feed.Source)
			scope = string(feed.Scope)
		} else {
			slog.Warn("[api] 订阅 RSS 时自动识别站点与类型失败", "url", link, "error", err)
		}
		if scope == "" && !body.RSS.Aggregate {
			scope = model.ScopeBangumiSubgroup
		}
		rssFeed = &model.RSSFeed{
			Name:          rssName,
			URL:           link,
			Source:        source,
			Scope:         scope,
			Parser:        parserName,
			IncludeFilter: body.RSS.IncludeFilter,
			ExcludeFilter: body.RSS.ExcludeFilter,
			Enabled:       true,
		}
		if err := s.db.RSS.Create(r.Context(), rssFeed); err != nil {
			slog.Error("[api] 保存 RSS 失败", "url", link, "error", err)
			writeError(w, http.StatusNotAcceptable, "Failed to save RSS", "保存 RSS 失败")
			return
		}
	} else if !rssFeed.Enabled {
		rssFeed.Enabled = true
		_ = s.db.RSS.SetEnabled(r.Context(), rssFeed.ID, true)
	}

	if _, _, err := s.saveAnimeAndSubscriptionFromDTO(r.Context(), body.Data, model.UintPtr(rssFeed.ID), false); err != nil {
		slog.Error("[api] 订阅新番保存番剧失败", "title", body.Data.OfficialTitle, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to save bangumi", "保存番剧规则失败")
		return
	}

	if s.program != nil && s.program.IsRunning() {
		if err := s.program.RefreshRSS(r.Context(), rssFeed); err != nil {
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

func matchesAnimeTitle(torrentName string, a *model.Anime) bool {
	lowerName := strings.ToLower(torrentName)
	for _, m := range a.TitleMappings {
		if m.RawTitle != "" && strings.Contains(torrentName, m.RawTitle) {
			return true
		}
		if m.NormTitle != "" && strings.Contains(lowerName, m.NormTitle) {
			return true
		}
	}
	if eff := a.EffectiveTitle(); eff != "" && strings.Contains(torrentName, eff) {
		return true
	}
	return a.Title != "" && strings.Contains(torrentName, a.Title)
}

// handleGetAllTorrents 返回指定番剧关联的所有种子（合并数据库记录与关联 RSS 中尚未入库的匹配种子）。
func (s *Server) handleGetAllTorrents(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusInternalServerError, "Database not available", "数据库未初始化")
		return
	}
	animeID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	a, err := s.db.Anime.GetByID(r.Context(), animeID)
	if err != nil {
		if errors.Is(err, apperrors.ErrNotFound) {
			writeJSON(w, http.StatusOK, []rssTorrentDTO{})
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load bangumi", "查询番剧失败")
		return
	}

	existing, err := s.db.Torrent.ListByAnimeIDs(r.Context(), []uint{animeID})
	if err != nil {
		slog.Error("[api] 查询番剧种子失败", "anime_id", animeID, "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to list torrents", "获取种子列表失败")
		return
	}

	seen := make(map[string]struct{}, len(existing))
	res := make([]rssTorrentDTO, 0, len(existing))
	for _, t := range existing {
		seen[t.Link] = struct{}{}
		res = append(res, rssTorrentDTO{
			TorrentID:  t.ID,
			Name:       t.Name,
			URL:        t.Link,
			Homepage:   t.Homepage,
			Subgroup:   t.Subgroup,
			Episode:    t.Episode,
			Downloaded: t.IsDownloaded(),
			Renamed:    t.IsRenamed(),
			Status:     t.Status,
			ErrorMsg:   t.ErrorMsg,
		})
	}

	// 收集该番剧所有订阅规则关联的去重 RSS 链接，补充尚未入库（如因过滤被跳过）的同番种子以供用户手动点击下载
	rssURLs := make([]string, 0, len(a.Subscriptions))
	seenRSS := make(map[string]struct{}, len(a.Subscriptions))
	for i := range a.Subscriptions {
		if a.Subscriptions[i].RSSFeed != nil && a.Subscriptions[i].RSSFeed.URL != "" {
			u := a.Subscriptions[i].RSSFeed.URL
			if _, ok := seenRSS[u]; !ok {
				seenRSS[u] = struct{}{}
				rssURLs = append(rssURLs, u)
			}
		}
	}

	for _, rssURL := range rssURLs {
		feed, err := s.rssClient.Fetch(r.Context(), rssURL)
		if err != nil {
			slog.Debug("[api] 拉取番剧 RSS 补充种子失败，仅返回数据库记录", "anime_id", animeID, "url", rssURL, "error", err)
			continue
		}
		var extraItems []rss.Item
		var extraLinks []string
		for _, it := range feed.Items {
			if _, ok := seen[it.TorrentURL]; ok || it.TorrentURL == "" {
				continue
			}
			if !matchesAnimeTitle(it.Title, a) {
				continue
			}
			seen[it.TorrentURL] = struct{}{}
			extraItems = append(extraItems, it)
			extraLinks = append(extraLinks, it.TorrentURL)
		}
		dbByLink, _ := s.db.Torrent.FindByLinks(r.Context(), extraLinks)
		for _, it := range extraItems {
			dto := rssTorrentDTO{
				Name:     it.Title,
				URL:      it.TorrentURL,
				Homepage: mikanHomepage(it),
			}
			if dbTorrent := dbByLink[it.TorrentURL]; dbTorrent != nil {
				dto.TorrentID = dbTorrent.ID
				dto.Subgroup = dbTorrent.Subgroup
				dto.Episode = dbTorrent.Episode
				dto.Downloaded = dbTorrent.IsDownloaded()
				dto.Renamed = dbTorrent.IsRenamed()
				dto.Status = dbTorrent.Status
				dto.ErrorMsg = dbTorrent.ErrorMsg
			}
			res = append(res, dto)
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

// resolveTorrentRef 支持按自增整数主键 (?id=123) 或链接 (?url=...) 定位种子记录。
func (s *Server) resolveTorrentRef(ctx context.Context, r *http.Request) (*model.Torrent, string, error) {
	if rawID := strings.TrimSpace(r.URL.Query().Get("id")); rawID != "" {
		if id, err := strconv.ParseUint(rawID, 10, 64); err == nil && id > 0 && s.db != nil {
			t, err := s.db.Torrent.GetByID(ctx, uint(id))
			if err != nil {
				return nil, "", err
			}
			return t, t.Link, nil
		}
	}
	link := strings.TrimSpace(r.URL.Query().Get("url"))
	if link == "" {
		return nil, "", nil
	}
	if s.db == nil {
		return nil, link, nil
	}
	t, err := s.db.Torrent.GetByURL(ctx, link)
	if err != nil {
		return nil, link, err
	}
	return t, link, nil
}

// handleDownloadTorrent 手动将指定种子提交给流水线执行下载。
func (s *Server) handleDownloadTorrent(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.program == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "后台服务未初始化")
		return
	}
	animeID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	a, err := s.db.Anime.GetByID(r.Context(), animeID)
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

	meta := parser.ParseTitle(body.Name)
	var matchedSub *model.Subscription
	for i := range a.Subscriptions {
		if a.Subscriptions[i].Subgroup == meta.Group {
			matchedSub = &a.Subscriptions[i]
			break
		}
	}
	if matchedSub == nil {
		matchedSub = primarySubscription(a.Subscriptions)
	}

	offset := 0
	var subID *uint
	if matchedSub != nil {
		offset = matchedSub.Offset
		subID = model.UintPtr(matchedSub.ID)
	}
	stdEp := 0
	if meta.Episode > 0 {
		stdEp = max(meta.Episode+offset, 0)
	}

	torrent := &model.Torrent{
		Link:           link,
		Name:           body.Name,
		Homepage:       body.Homepage,
		Subgroup:       meta.Group,
		Resolution:     meta.Resolution,
		RawEpisode:     meta.Episode,
		Episode:        stdEp,
		IsSpecial:      meta.Point5,
		Version:        meta.EffectiveVersion(),
		AnimeID:        model.UintPtr(a.ID),
		SubscriptionID: subID,
		Anime:          a,
		Subscription:   matchedSub,
		Status:         model.TorrentPending,
	}
	if err := s.program.SubmitDownload(r.Context(), torrent, a); err != nil {
		slog.Error("[api] 提交手动下载任务失败", "link", link, "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to submit download", "提交下载任务失败")
		return
	}
	writeSuccess(w, "Download task submitted.", "已提交下载任务。")
}

// handleRetryTorrent 按失败阶段精准重试指定种子（支持 ?id=<torrent_id> 或 ?url=<link>）。
func (s *Server) handleRetryTorrent(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeError(w, http.StatusInternalServerError, "Service not available", "后台服务未初始化")
		return
	}
	_, link, err := s.resolveTorrentRef(r.Context(), r)
	if err != nil && link == "" {
		writeError(w, http.StatusNotAcceptable, "Torrent not found", "找不到该种子记录")
		return
	}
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
	existing, link, err := s.resolveTorrentRef(r.Context(), r)
	if link == "" && existing == nil && err == nil {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}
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
	animeID, err := parseBangumiIDQuery(r)
	if err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid bangumi ID", "无效的番剧 ID")
		return
	}
	t, link, err := s.resolveTorrentRef(r.Context(), r)
	name := r.URL.Query().Get("name")
	if link == "" && t == nil {
		writeError(w, http.StatusNotAcceptable, "Torrent URL is required", "种子链接不能为空")
		return
	}

	if s.program != nil {
		s.program.CancelTorrent(r.Context(), link)
	}

	if err != nil {
		if !errors.Is(err, apperrors.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, "Failed to query torrent", "查询种子失败")
			return
		}
		t = &model.Torrent{
			Link:    link,
			Name:    name,
			AnimeID: model.UintPtr(animeID),
		}
	}
	if t.Name == "" {
		t.Name = name
	}
	t.AnimeID = model.UintPtr(animeID)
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
