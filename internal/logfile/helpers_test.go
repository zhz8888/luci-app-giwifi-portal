package logfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLoggerDefaultsForNilAndZeroValues 验证 nil/零值 Logger 的 Keep、Trim 与时钟回退。
func TestLoggerDefaultsForNilAndZeroValues(t *testing.T) {
	var nilLogger *Logger
	if got := nilLogger.keepLines(); got != Keep {
		t.Fatalf("nil Logger.keepLines = %d，期望 %d", got, Keep)
	}
	if got := nilLogger.trimAt(); got != Trim {
		t.Fatalf("nil Logger.trimAt = %d，期望 %d", got, Trim)
	}
	before := time.Now().Add(-time.Second)
	nilNow := nilLogger.now()
	after := time.Now().Add(time.Second)
	if nilNow.Before(before) || nilNow.After(after) {
		t.Fatalf("nil Logger.now = %v，应接近当前时间", nilNow)
	}

	zero := &Logger{}
	if got := zero.keepLines(); got != Keep {
		t.Fatalf("零值 Keep 回退 = %d，期望 %d", got, Keep)
	}
	if got := zero.trimAt(); got != Trim {
		t.Fatalf("零值 Trim 回退 = %d，期望 %d", got, Trim)
	}
	if got := zero.now(); got.IsZero() {
		t.Fatal("零值 Logger.now 不应返回零时间")
	}
	custom := &Logger{Keep: 7, Trim: 9, Now: fixedNow}
	if got := custom.keepLines(); got != 7 {
		t.Fatalf("自定义 Keep = %d，期望 7", got)
	}
	if got := custom.trimAt(); got != 9 {
		t.Fatalf("自定义 Trim = %d，期望 9", got)
	}
	if got := custom.now(); !got.Equal(fixedNow()) {
		t.Fatalf("注入时钟返回 %v，期望 %v", got, fixedNow())
	}
}

// TestWriteOnNilLoggerAndZeroConfig 验证 nil/空路径写入为无操作，零值配置使用默认裁剪阈值与系统时钟。
func TestWriteOnNilLoggerAndZeroConfig(t *testing.T) {
	var nilLogger *Logger
	nilLogger.Write(true, "不应写入", "login", "u")
	(&Logger{}).Write(true, "空路径应按无操作处理", "login", "u")

	path := filepath.Join(t.TempDir(), "giwifi-portal.log")
	logger := &Logger{Path: path}
	for i := 0; i < Trim+1; i++ {
		logger.Write(true, fmt.Sprintf("line-%d", i), "login", "u")
	}
	lines := mustLines(t, path)
	if len(lines) != Keep {
		t.Fatalf("默认阈值裁剪后行数 = %d，期望 %d", len(lines), Keep)
	}
	if len(lines) == 0 || !strings.Contains(lines[0], "line-51") || !strings.Contains(lines[len(lines)-1], "line-100") {
		t.Fatalf("裁剪后保留范围错误: 首行=%q 末行=%q", lines[0], lines[len(lines)-1])
	}
}

// TestTrimIfNeededMissingFileAndKeepLargerThanLines 验证裁剪前读取失败直接返回，以及 Keep 大于现有行数时保留全部行。
func TestTrimIfNeededMissingFileAndKeepLargerThanLines(t *testing.T) {
	missing := &Logger{Path: filepath.Join(t.TempDir(), "missing.log"), Trim: 1, Keep: 1}
	missing.trimIfNeeded()
	if _, err := os.Stat(missing.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("文件不存在时裁剪不应创建日志文件: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "giwifi-portal.log")
	original := "第一行\n第二行\n第三行\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}
	logger := &Logger{Path: path, Trim: 2, Keep: 100}
	logger.trimIfNeeded()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取裁剪后日志失败: %v", err)
	}
	if string(data) != original {
		t.Fatalf("Keep 大于现有行数时应保留全部内容，得到 %q", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "giwifi-portal.log" {
		t.Fatalf("裁剪后残留临时文件: %v", entries)
	}
}

// TestReadAPIsOnNilLogger 验证 nil Logger 读取行为稳定且不 panic。
func TestReadAPIsOnNilLogger(t *testing.T) {
	var nilLogger *Logger
	if _, err := nilLogger.ReadRecent(5); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("nil Logger.ReadRecent 错误 = %v，期望 os.ErrInvalid", err)
	}
	if got := nilLogger.ReadAll(); got == nil || len(got) != 0 {
		t.Fatalf("nil Logger.ReadAll = %#v，期望非 nil 空切片", got)
	}
}
