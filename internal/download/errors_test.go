package download

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"goto-bangumi/internal/apperrors"
)

func TestClassifyGRPC(t *testing.T) {
	tests := []struct {
		name string
		err  error
		kind error // 期望的 Kind，nil 表示不打任何标签
	}{
		{"Unavailable", status.Error(codes.Unavailable, "down"), apperrors.ErrTransient},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "slow"), apperrors.ErrTransient},
		{"ResourceExhausted", status.Error(codes.ResourceExhausted, "rate limited"), apperrors.ErrTransient},
		{"Aborted", status.Error(codes.Aborted, "aborted"), apperrors.ErrTransient},
		{"Unauthenticated", status.Error(codes.Unauthenticated, "bad token"), apperrors.ErrConfig},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "denied"), apperrors.ErrConfig},
		{"NotFound", status.Error(codes.NotFound, "missing"), apperrors.ErrNotFound},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "bad path"), nil},
		{"AlreadyExists", status.Error(codes.AlreadyExists, "exists"), nil},
	}
	kinds := []error{apperrors.ErrTransient, apperrors.ErrConfig, apperrors.ErrNotFound}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyGRPC(context.Background(), "op", tt.err)
			for _, k := range kinds {
				if want := k == tt.kind; errors.Is(got, k) != want {
					t.Errorf("errors.Is(err, %v) = %v, want %v (err=%v)", k, !want, want, got)
				}
			}
			// 原始 gRPC 错误保留在链中
			if !errors.Is(got, tt.err) {
				t.Fatalf("original error not wrapped: %v", got)
			}
		})
	}
}

func TestClassifyGRPC_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := classifyGRPC(ctx, "op", status.Error(codes.Unavailable, "x"))
	if !errors.Is(got, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", got)
	}
	if apperrors.IsRetryable(got) {
		t.Fatal("classifyGRPC should not classify a canceled ctx as retryable")
	}
}
