// Package apperrors 定义全项目统一的错误语义类别（Kind）。
//
// 约定：
//   - 只在边界层（network、download、parser、database、core 对外方法）用 Mark 打标签
//   - 中间层只用 fmt.Errorf("op: %w", err) 补充上下文，不重新打标签，也不剥掉标签
//   - 消费层只用 errors.Is 判断 Kind 做决定
//   - ctx 取消/超时原样返回 ctx.Err()，不打任何标签
//   - 新增 Kind 的门槛：至少有一个消费方要根据它走不同分支
package apperrors

import (
	"context"
	"errors"
)

// Kind 哨兵：表示错误的语义类别，只用 errors.Is 判断，不用于展示
var (
	ErrTransient   = errors.New("transient")   // 暂时性故障（连接失败、超时、429/5xx、gRPC Unavailable 等），稍后重试可能成功
	ErrNotFound    = errors.New("not found")   // 目标不存在（数据库记录、种子、TMDB/Mikan 条目等）
	ErrConfig      = errors.New("config")      // 配置/鉴权有误（token 无效、路径非法等），需要用户修正，重试无意义
	ErrInvalid     = errors.New("invalid")     // 调用方输入非法
	ErrUnavailable = errors.New("unavailable") // 本服务当前不可用（如后台服务未运行）
)

// kindError 给 err 打上 kind 标签：Error() 原样输出 err，不污染错误信息；
// Unwrap 同时返回 kind 和 err，errors.Is 既能识别 kind，也能识别原始原因（gorm、ctx、gRPC 等）
type kindError struct {
	kind error
	err  error
}

func (e *kindError) Error() string   { return e.err.Error() }
func (e *kindError) Unwrap() []error { return []error{e.kind, e.err} }

// Mark 给 err 打上 kind 标签；err 为 nil 时返回 nil
func Mark(err error, kind error) error {
	if err == nil {
		return nil
	}
	return &kindError{kind: kind, err: err}
}

// New 创建一个带 kind 的新错误，等价于 Mark(errors.New(msg), kind)
func New(kind error, msg string) error {
	return Mark(errors.New(msg), kind)
}

// IsRetryable 判断错误是否可重试；ctx 取消/超时不可重试
func IsRetryable(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, ErrTransient)
}
