// Package version 的默认版本测试。
package version

import "testing"

// TestDefaultVersion 验证未注入 ldflags 时源码默认版本与发布版本一致。
func TestDefaultVersion(t *testing.T) {
	if Version != "1.0.0_rc1" {
		t.Fatalf("默认 Version = %q，期望 1.0.0_rc1", Version)
	}
}
