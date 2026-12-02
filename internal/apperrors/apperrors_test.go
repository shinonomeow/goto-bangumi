package apperrors

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestMark(t *testing.T) {
	cause := errors.New("dial tcp: connection refused")
	err := fmt.Errorf("list torrents: %w", Mark(cause, ErrTransient))

	if !errors.Is(err, ErrTransient) {
		t.Fatalf("errors.Is(err, ErrTransient) = false, want true")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("original cause lost in chain: %v", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("errors.Is(err, ErrNotFound) = true, want false")
	}
	// 打标签不改变错误信息
	if got, want := err.Error(), "list torrents: dial tcp: connection refused"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestMarkNil(t *testing.T) {
	if err := Mark(nil, ErrTransient); err != nil {
		t.Fatalf("Mark(nil) = %v, want nil", err)
	}
}

func TestNew(t *testing.T) {
	err := New(ErrUnavailable, "background service not running")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("errors.Is(err, ErrUnavailable) = false, want true")
	}
	if got, want := err.Error(), "background service not running"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"普通错误", errors.New("boom"), false},
		{"Transient", Mark(errors.New("timeout"), ErrTransient), true},
		{"包装后的Transient", fmt.Errorf("op: %w", Mark(errors.New("timeout"), ErrTransient)), true},
		{"Config不可重试", Mark(errors.New("401"), ErrConfig), false},
		{"NotFound不可重试", Mark(errors.New("404"), ErrNotFound), false},
		{"ctx取消不可重试", context.Canceled, false},
		{"被标成Transient的ctx取消也不可重试", Mark(context.Canceled, ErrTransient), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsRetryable(tt.err); got != tt.want {
				t.Fatalf("IsRetryable(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
