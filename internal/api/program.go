package api

import (
	"log/slog"
	"net/http"
	"time"
)

type programStatusResponse struct {
	Status  bool   `json:"status"`
	Version string `json:"version"`
}

func (s *Server) handleProgramStatus(w http.ResponseWriter, _ *http.Request) {
	running := false
	if s.program != nil {
		running = s.program.IsRunning()
	}
	writeJSON(w, http.StatusOK, programStatusResponse{
		Status:  running,
		Version: s.version,
	})
}

func (s *Server) handleProgramStart(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeError(w, http.StatusNotAcceptable, "Program manager not available", "后台程序管理器未初始化")
		return
	}
	if err := s.program.Start(r.Context()); err != nil {
		slog.Error("[api] 启动后台程序失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to start program", "启动程序失败")
		return
	}
	writeSuccess(w, "Program started.", "程序已启动。")
}

func (s *Server) handleProgramStop(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeError(w, http.StatusNotAcceptable, "Program manager not available", "后台程序管理器未初始化")
		return
	}
	if err := s.program.Stop(r.Context()); err != nil {
		slog.Error("[api] 暂停后台程序失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to stop program", "暂停程序失败")
		return
	}
	writeSuccess(w, "Program stopped.", "程序已暂停。")
}

func (s *Server) handleProgramRestart(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeError(w, http.StatusNotAcceptable, "Program manager not available", "后台程序管理器未初始化")
		return
	}
	if err := s.program.Reload(r.Context()); err != nil {
		slog.Error("[api] 重载后台程序失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to restart program", "重载程序失败")
		return
	}
	writeSuccess(w, "Program restarted.", "程序已重载。")
}

func (s *Server) handleProgramShutdown(w http.ResponseWriter, _ *http.Request) {
	writeSuccess(w, "Program shutting down.", "程序正在关闭。")
	if s.shutdown != nil {
		// 延迟片刻触发关闭，确保本次 HTTP 响应先顺利发回客户端
		time.AfterFunc(100*time.Millisecond, s.shutdown)
	}
}

func (s *Server) handleCheckDownloader(w http.ResponseWriter, r *http.Request) {
	if s.program == nil {
		writeJSON(w, http.StatusOK, false)
		return
	}
	if err := s.program.CheckDownloader(r.Context()); err != nil {
		slog.Debug("[api] 下载器连通性检查未通过", "error", err)
		writeJSON(w, http.StatusOK, false)
		return
	}
	writeJSON(w, http.StatusOK, true)
}
