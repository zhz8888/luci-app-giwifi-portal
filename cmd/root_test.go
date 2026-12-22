package cmd

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/version"
)

// executeAndCapture 在隔离 os.Args 与 os.Stdout 的情况下调用 Execute。
func executeAndCapture(t *testing.T, args ...string) (int, string) {
	t.Helper()
	oldArgs := os.Args
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建管道失败: %v", err)
	}
	os.Args = append([]string{"giwifi-portal"}, args...)
	os.Stdout = w
	t.Cleanup(func() {
		os.Args = oldArgs
		os.Stdout = oldStdout
	})
	code := Execute()
	_ = w.Close()
	os.Stdout = oldStdout
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("读取标准输出失败: %v", readErr)
	}
	return code, string(data)
}

// TestExecuteVersionCommand 验证信号包装后的入口仍能正确输出版本并返回 0。
func TestExecuteVersionCommand(t *testing.T) {
	code, output := executeAndCapture(t, "--version")
	if code != 0 {
		t.Fatalf("--version 退出码 = %d，期望 0", code)
	}
	want := "giwifi-portal " + version.Version
	if !strings.Contains(output, want) {
		t.Fatalf("--version 输出 = %q，期望包含 %q", output, want)
	}
}

// TestExecuteUnknownCommand 验证未知子命令输出用法并返回退出码 2。
func TestExecuteUnknownCommand(t *testing.T) {
	code, output := executeAndCapture(t, "definitely-unknown")
	if code != 2 {
		t.Fatalf("未知子命令退出码 = %d，期望 2", code)
	}
	if !strings.Contains(output, "Usage: giwifi-portal") {
		t.Fatalf("未知子命令输出缺少用法: %q", output)
	}
}
