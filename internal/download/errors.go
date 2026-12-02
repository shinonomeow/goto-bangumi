package download

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"goto-bangumi/internal/apperrors"
)

// 下载器错误分类约定（各下载器实现统一遵守，消费方只用 errors.Is 判断 Kind）:
//   - 网络或服务暂时不可用: apperrors.ErrTransient，调用方可有限次重试
//   - token 为空/无效、无权限、SavePath 不存在/不是目录/只读等需要用户修正的问题: apperrors.ErrConfig
//   - 种子、离线任务或落盘文件不存在: apperrors.ErrNotFound
//   - 其他错误（重命名目标已存在、参数非法、响应解析失败等）: 普通 error，重试没有意义
//   - ctx 已取消时原样返回 ctx.Err()，不打任何标签
//
// HTTP 下载器（qBittorrent）直接透传 network.Client 按 HTTP 通用语义打好的标签；
// gRPC 下载器（CloudDrive2）通过 classifyGRPC 集中映射。

// classifyGRPC 将 gRPC 调用失败的错误映射为 Kind；op 用于补充上下文。
func classifyGRPC(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	wrapped := fmt.Errorf("%s: %w", op, err)
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		return apperrors.Mark(wrapped, apperrors.ErrTransient)
	case codes.Unauthenticated, codes.PermissionDenied:
		return apperrors.Mark(wrapped, apperrors.ErrConfig)
	case codes.NotFound:
		return apperrors.Mark(wrapped, apperrors.ErrNotFound)
	default:
		return wrapped
	}
}
