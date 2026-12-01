package download

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"goto-bangumi/internal/apperrors"
)

func TestRPCErrorClassification(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		network bool
	}{
		{"Unavailable", status.Error(codes.Unavailable, "down"), true},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "slow"), true},
		{"Unauthenticated", status.Error(codes.Unauthenticated, "bad token"), false},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "bad path"), false},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "denied"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rpcError(context.Background(), "op", tt.err)
			if apperrors.IsNetworkError(got) != tt.network {
				t.Fatalf("IsNetworkError = %v, want %v (err=%v)", !tt.network, tt.network, got)
			}
			if !errors.Is(got, tt.err) {
				t.Fatalf("original error not wrapped: %v", got)
			}
		})
	}
}

func TestClassifyQBError(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		network bool
	}{
		{
			name:    "连接失败保留NetworkError",
			err:     &apperrors.NetworkError{Err: errors.New("connection refused")},
			network: true,
		},
		{
			name:    "2xx读取响应体中断保留NetworkError",
			err:     &apperrors.NetworkError{Err: errors.New("unexpected EOF"), StatusCode: http.StatusOK},
			network: true,
		},
		{
			name:    "ctx取消不是NetworkError",
			err:     context.Canceled,
			network: false,
		},
		{
			name:    "401鉴权失败不是NetworkError",
			err:     &apperrors.NetworkError{Err: errors.New("HTTP 401"), StatusCode: http.StatusUnauthorized},
			network: false,
		},
		{
			name:    "403鉴权失败不是NetworkError",
			err:     &apperrors.NetworkError{Err: errors.New("HTTP 403"), StatusCode: http.StatusForbidden},
			network: false,
		},
		{
			name:    "500状态码不是NetworkError",
			err:     &apperrors.NetworkError{Err: errors.New("HTTP 500"), StatusCode: http.StatusInternalServerError},
			network: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyQBError("测试", tt.err)
			if apperrors.IsNetworkError(got) != tt.network {
				t.Fatalf("IsNetworkError = %v, want %v (err=%v)", !tt.network, tt.network, got)
			}
		})
	}
}

func TestRPCErrorNotNetworkWhenContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if apperrors.IsNetworkError(rpcError(ctx, "op", status.Error(codes.Unavailable, "x"))) {
		t.Fatal("rpcError should not classify a canceled ctx as network error")
	}
}
