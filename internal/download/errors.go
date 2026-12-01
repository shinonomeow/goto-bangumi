package download

import (
	"context"
	"fmt"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"goto-bangumi/internal/apperrors"
)

// 下载器错误分类约定:
//   - 请求没能送达/完成(连接失败、超时、响应体读取中断、gRPC Unavailable)返回 NetworkError, 调用方可稍后重试
//   - 其他错误(状态码异常、解析错误、gRPC 的 InvalidArgument/Unauthenticated 等)返回普通 error, 重试没有意义
//   - ctx 已取消时原样返回, 不是网络问题

// classifyQBError 将 network.Client 返回的错误映射为 qBittorrent 下载器错误分类:
//   - 状态码为 0 或 2xx（传输失败、2xx 读取中断、ctx 取消、JSON 解析错误）原样保留
//   - 401/403 返回明确的鉴权失败普通错误
//   - 其他非 2xx 状态码返回普通错误（不再作为 NetworkError 重试）
func classifyQBError(op string, err error) error {
	if err == nil {
		return nil
	}
	code := apperrors.GetStatusCode(err)
	if code == 0 || (code >= http.StatusOK && code < http.StatusMultipleChoices) {
		return err
	}
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("[qBittorrent] API key 无效，请检查 token 配置（需要 qBittorrent 5.2.0+）")
	default:
		return fmt.Errorf("[qBittorrent] %s失败：状态码 %d", op, code)
	}
}

// rpcError 包装 gRPC 调用失败的错误, 只有 Unavailable 和 DeadlineExceeded 视为网络错误
func rpcError(ctx context.Context, op string, err error) error {
	if ctx.Err() == nil {
		switch status.Code(err) {
		case codes.Unavailable, codes.DeadlineExceeded:
			return &apperrors.NetworkError{Err: fmt.Errorf("%s: %w", op, err)}
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}
