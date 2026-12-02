package logger

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func resetState(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	origDefault := slog.Default()
	t.Cleanup(func() {
		Close()
		handler = nil
		slog.SetDefault(origDefault)
		Logger = nil
		logLevel.Set(slog.LevelInfo)
	})
}

func TestInit_DefaultLevelIsInfo(t *testing.T) {
	resetState(t)
	Init()

	if Logger == nil {
		t.Fatal("Logger is nil after Init")
	}
	if logLevel.Level() != slog.LevelInfo {
		t.Errorf("expected default level Info, got %v", logLevel.Level())
	}
	if Logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Debug should be suppressed at default Info level")
	}
	if !Logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Info should be enabled at default Info level")
	}

	SetLevel(slog.LevelDebug)
	if !Logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Debug should pass after SetLevel(Debug)")
	}

	SetLevel(slog.LevelWarn)
	if Logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Info should be filtered after SetLevel(Warn)")
	}
	if !Logger.Enabled(context.Background(), slog.LevelWarn) {
		t.Error("Warn should pass after SetLevel(Warn)")
	}
}

func TestInit_OutputFormat(t *testing.T) {
	resetState(t)

	buf := &bytes.Buffer{}
	lv := new(slog.LevelVar)
	h := &CustomHandler{writer: buf, level: lv}

	ts := time.Date(2024, 3, 15, 10, 20, 30, 0, time.UTC)
	r := slog.NewRecord(ts, slog.LevelInfo, "测试消息", 0)
	r.AddAttrs(slog.String("key", "val"))

	if err := h.Handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	for _, want := range []string{
		"[2024-03-15 10:20:30]",
		"INFO:",
		"测试消息",
		"key=val",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
	if !strings.HasSuffix(out, "\n") {
		t.Errorf("output should end with newline: %q", out)
	}
}

func TestReadAndClearLog(t *testing.T) {
	resetState(t)

	// 初始化前日志文件不存在，应返回空字符串且无报错
	content, err := ReadLog()
	if err != nil {
		t.Fatalf("ReadLog before Init error = %v", err)
	}
	if content != "" {
		t.Fatalf("ReadLog before Init = %q, want empty", content)
	}

	Init()
	Logger.Info("第一条测试日志")

	content, err = ReadLog()
	if err != nil {
		t.Fatalf("ReadLog error = %v", err)
	}
	if !strings.Contains(content, "第一条测试日志") {
		t.Fatalf("ReadLog = %q, want containing 第一条测试日志", content)
	}

	if err := ClearLog(); err != nil {
		t.Fatalf("ClearLog error = %v", err)
	}
	content, err = ReadLog()
	if err != nil {
		t.Fatalf("ReadLog after ClearLog error = %v", err)
	}
	if content != "" {
		t.Fatalf("ReadLog after ClearLog = %q, want empty", content)
	}

	// 清空后继续写入应自动重新打开文件
	Logger.Info("清空后的新日志")
	content, err = ReadLog()
	if err != nil {
		t.Fatalf("ReadLog after rewrite error = %v", err)
	}
	if !strings.Contains(content, "清空后的新日志") {
		t.Fatalf("ReadLog after rewrite = %q, want containing 清空后的新日志", content)
	}
}
