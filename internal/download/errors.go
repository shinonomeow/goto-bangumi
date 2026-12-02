package download

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"goto-bangumi/internal/apperrors"
)

// 下载器错误分类约定（消费方只关心 apperrors.IsRetryable 决定是否重试）:
//   - 网络或服务暂时不可用: apperrors.ErrTransient，调用方可有限次重试
//   - 其余确定性错误（token 无效、SavePath 非法、种子/文件不存在、重命名冲突等）: 普通 error（或透传 network 标签），直接打印文案并终止，不重试
//   - ctx 已取消时原样返回 ctx.Err()，不打任何标签
//
// HTTP 下载器（qBittorrent）直接透传 network.Client 的错误；
// gRPC 下载器（CloudDrive2）通过 classifyGRPC 将暂时性 gRPC 状态码标记为 ErrTransient。

// classifyGRPC 将 gRPC 调用失败的错误按是否可重试分类；op 用于补充上下文。
func classifyGRPC(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	wrapped := fmt.Errorf("%s: %w", op, err)
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		return apperrors.Mark(wrapped, apperrors.ErrTransient)
	default:
		return wrapped
	}
}
