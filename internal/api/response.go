package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// apiResponse 与前端 ApiSuccess / ApiError 约定的统一双语消息格式。
type apiResponse struct {
	MsgEN string `json:"msg_en"`
	MsgZH string `json:"msg_zh"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSuccess(w http.ResponseWriter, msgEN, msgZH string) {
	writeJSON(w, http.StatusOK, apiResponse{
		MsgEN: msgEN,
		MsgZH: msgZH,
	})
}

func writeError(w http.ResponseWriter, status int, msgEN, msgZH string) {
	writeJSON(w, status, apiResponse{
		MsgEN: msgEN,
		MsgZH: msgZH,
	})
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("empty request body")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	return nil
}

func parseUintPathValue(r *http.Request, name string) (uint, error) {
	raw := r.PathValue(name)
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		return 0, fmt.Errorf("invalid %s: %q", name, raw)
	}
	return uint(v), nil
}
