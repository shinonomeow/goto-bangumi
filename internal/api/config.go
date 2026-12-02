package api

import (
	"log/slog"
	"net/http"
	"slices"

	"goto-bangumi/internal/model"
)

type programConfigDTO struct {
	RssTime     int  `json:"rss_time"`
	WebuiPort   int  `json:"webui_port"`
	DebugEnable bool `json:"debug_enable"`
}

type downloaderConfigDTO struct {
	Type      string `json:"type"`
	Host      string `json:"host"`
	Token     string `json:"token"`
	Path      string `json:"path"`
	MediaPath string `json:"media_path"`
	SSL       bool   `json:"ssl"`
}

type rssParserConfigDTO struct {
	Enable         bool     `json:"enable"`
	Language       string   `json:"language"`
	MikanCustomURL string   `json:"mikan_custom_url"`
	TmdbAPIKey     string   `json:"tmdb_api_key"`
	Include        []string `json:"include"`
	Filter         []string `json:"filter"`
}

type renameConfigDTO struct {
	Enable       bool   `json:"enable"`
	EpsComplete  bool   `json:"eps_complete"`
	RenameMethod string `json:"rename_method"`
	Year         bool   `json:"year"`
	Group        bool   `json:"group"`
}

type notificationConfigDTO struct {
	Enable bool   `json:"enable"`
	Type   string `json:"type"`
	Token  string `json:"token"`
	ChatID string `json:"chat_id"`
}

type proxyConfigDTO struct {
	Enable   bool   `json:"enable"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// configDTO 对齐 Go 后端配置结构（下载器仅保留 token、重命名区段名为 rename、包含 tmdb_api_key、移除 experimental_openai）。
type configDTO struct {
	Program      programConfigDTO      `json:"program"`
	Downloader   downloaderConfigDTO   `json:"downloader"`
	RSSParser    rssParserConfigDTO    `json:"rss_parser"`
	Rename       renameConfigDTO       `json:"rename"`
	Notification notificationConfigDTO `json:"notification"`
	Proxy        proxyConfigDTO        `json:"proxy"`
}

func configToDTO(cfg *model.Config) configDTO {
	include := slices.Clone(cfg.Parser.Include)
	if include == nil {
		include = []string{}
	}
	filter := slices.Clone(cfg.Parser.Filter)
	if filter == nil {
		filter = []string{}
	}

	return configDTO{
		Program: programConfigDTO{
			RssTime:     cfg.Program.RssTime,
			WebuiPort:   cfg.Program.WebuiPort,
			DebugEnable: cfg.Program.DebugEnable,
		},
		Downloader: downloaderConfigDTO{
			Type:      cfg.Downloader.Type,
			Host:      cfg.Downloader.Host,
			Token:     cfg.Downloader.Token,
			Path:      cfg.Downloader.SavePath,
			MediaPath: cfg.Downloader.MediaPath,
			SSL:       cfg.Downloader.Ssl,
		},
		RSSParser: rssParserConfigDTO{
			Enable:         cfg.Parser.Enable,
			Language:       cfg.Parser.Language,
			MikanCustomURL: cfg.Parser.MikanCustomURL,
			TmdbAPIKey:     cfg.Parser.TmdbAPIKey,
			Include:        include,
			Filter:         filter,
		},
		Rename: renameConfigDTO{
			Enable:       cfg.Rename.Enable,
			EpsComplete:  cfg.Rename.EpsComplete,
			RenameMethod: cfg.Rename.RenameMethod,
			Year:         cfg.Rename.Year,
			Group:        cfg.Rename.Group,
		},
		Notification: notificationConfigDTO{
			Enable: cfg.Notification.Enable,
			Type:   cfg.Notification.Type,
			Token:  cfg.Notification.Token,
			ChatID: cfg.Notification.ChatID,
		},
		Proxy: proxyConfigDTO{
			Enable:   cfg.Proxy.Enable,
			Type:     cfg.Proxy.Type,
			Host:     cfg.Proxy.Host,
			Port:     cfg.Proxy.Port,
			Username: cfg.Proxy.Username,
			Password: cfg.Proxy.Password,
		},
	}
}

func applyConfigDTO(dst *model.Config, src configDTO) {
	// 保留登录密码，仅允许通过 /api/v1/auth/update 修改
	dst.Program.RssTime = src.Program.RssTime
	dst.Program.WebuiPort = src.Program.WebuiPort
	dst.Program.DebugEnable = src.Program.DebugEnable

	dst.Downloader = model.DownloaderConfig{
		Type:      src.Downloader.Type,
		SavePath:  src.Downloader.Path,
		MediaPath: src.Downloader.MediaPath,
		Host:      src.Downloader.Host,
		Ssl:       src.Downloader.SSL,
		Token:     src.Downloader.Token,
	}

	dst.Parser = model.RssParserConfig{
		Enable:         src.RSSParser.Enable,
		Filter:         slices.Clone(src.RSSParser.Filter),
		Include:        slices.Clone(src.RSSParser.Include),
		Language:       src.RSSParser.Language,
		MikanCustomURL: src.RSSParser.MikanCustomURL,
		TmdbAPIKey:     src.RSSParser.TmdbAPIKey,
	}

	dst.Rename = model.BangumiRenameConfig{
		Enable:       src.Rename.Enable,
		EpsComplete:  src.Rename.EpsComplete,
		RenameMethod: src.Rename.RenameMethod,
		Year:         src.Rename.Year,
		Group:        src.Rename.Group,
	}

	dst.Notification = model.NotificationConfig{
		Enable: src.Notification.Enable,
		Type:   src.Notification.Type,
		Token:  src.Notification.Token,
		ChatID: src.Notification.ChatID,
	}

	dst.Proxy = model.ProxyConfig{
		Enable:   src.Proxy.Enable,
		Type:     src.Proxy.Type,
		Host:     src.Proxy.Host,
		Port:     src.Proxy.Port,
		Username: src.Proxy.Username,
		Password: src.Proxy.Password,
	}
}

func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	cfg := s.getConfig()
	if cfg == nil {
		writeError(w, http.StatusInternalServerError, "Config not initialized", "配置未初始化")
		return
	}
	writeJSON(w, http.StatusOK, configToDTO(cfg))
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var body configDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid config payload", "配置参数格式错误")
		return
	}
	if err := s.updateConfig(func(c *model.Config) {
		applyConfigDTO(c, body)
	}); err != nil {
		slog.Error("[api] 更新配置失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to save config", "保存配置失败")
		return
	}
	writeSuccess(w, "Config updated.", "配置已更新。")
}

func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	var body notificationConfigDTO
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid notification payload", "通知配置格式错误")
		return
	}
	cfg := &model.NotificationConfig{
		Enable: body.Enable,
		Type:   body.Type,
		Token:  body.Token,
		ChatID: body.ChatID,
	}
	if err := s.testNotify(r.Context(), cfg); err != nil {
		slog.Warn("[api] 测试通知发送失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to send test notification: "+err.Error(), "测试通知发送失败："+err.Error())
		return
	}
	writeSuccess(w, "Test notification sent.", "测试通知发送成功。")
}
