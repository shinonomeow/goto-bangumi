package api

import (
	"log/slog"
	"net/http"
)

func (s *Server) handleGetLog(w http.ResponseWriter, _ *http.Request) {
	content, err := s.readLog()
	if err != nil {
		slog.Error("[api] 读取日志失败", "error", err)
		writeError(w, http.StatusInternalServerError, "Failed to read log", "读取日志失败")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(content))
}

func (s *Server) handleClearLog(w http.ResponseWriter, _ *http.Request) {
	if err := s.clearLog(); err != nil {
		slog.Error("[api] 清空日志失败", "error", err)
		writeError(w, http.StatusNotAcceptable, "Failed to clear log", "清空日志失败")
		return
	}
	writeSuccess(w, "Log cleared.", "日志已清空。")
}
