package network

import (
	"context"
	"fmt"
	"net/http"

	"goto-bangumi/internal/apperrors"
)

// 网络层错误分类约定（按 HTTP 通用语义，与具体业务 API 无关）:
//   - 调用方 ctx 已取消/超时: 原样返回 ctx.Err()，不打标签
//   - 构造请求失败（URL 非法）: 普通 error（确定性错误）
//   - 传输失败、Client 自身超时、读响应体中断: ErrTransient
//   - 429、5xx（transport 层退避重试后仍失败）: ErrTransient
//   - 401、403: ErrConfig
//   - 404: ErrNotFound
//   - 其他非 2xx: 普通 error，不打标签
// 适配器（download、parser、poster）直接透传即可；语义不同的场景由适配器自行覆盖。

// CheckStatus 按 HTTP 通用语义把非 2xx 状态码映射为带 Kind 的错误；2xx 返回 nil。
// 状态码只保留在错误信息里供排查。
func CheckStatus(req *http.Request, code int) error {
	if code >= http.StatusOK && code < http.StatusMultipleChoices {
		return nil
	}
	err := fmt.Errorf("%s %s: HTTP %d %s", req.Method, req.URL.Redacted(), code, http.StatusText(code))
	switch {
	case code == http.StatusTooManyRequests || code >= http.StatusInternalServerError:
		return apperrors.Mark(err, apperrors.ErrTransient)
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return apperrors.Mark(err, apperrors.ErrConfig)
	case code == http.StatusNotFound:
		return apperrors.Mark(err, apperrors.ErrNotFound)
	default:
		return err
	}
}

// TransportError 将传输阶段（发送请求、读取响应体）的失败分类：
// 调用方 ctx 已结束时原样返回 ctx.Err()，否则标记为 ErrTransient。
func TransportError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return apperrors.Mark(err, apperrors.ErrTransient)
}
