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
		name      string
		err       error
		retryable bool
	}{
		{"Unavailable", status.Error(codes.Unavailable, "down"), true},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "slow"), true},
		{"ResourceExhausted", status.Error(codes.ResourceExhausted, "rate limited"), true},
		{"Aborted", status.Error(codes.Aborted, "aborted"), true},
		{"Unauthenticated", status.Error(codes.Unauthenticated, "bad token"), false},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "denied"), false},
		{"NotFound", status.Error(codes.NotFound, "missing"), false},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "bad path"), false},
		{"AlreadyExists", status.Error(codes.AlreadyExists, "exists"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyGRPC(context.Background(), "op", tt.err)
			if apperrors.IsRetryable(got) != tt.retryable {
				t.Errorf("IsRetryable(err) = %v, want %v (err=%v)", !tt.retryable, tt.retryable, got)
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
