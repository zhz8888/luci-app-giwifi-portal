package portal

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestParseAuthResponseErrorSnippetIsRuneSafe 验证解析认证响应ErrorSnippet已Rune安全相关行为。
func TestParseAuthResponseErrorSnippetIsRuneSafe(t *testing.T) {
	// 200 字节截断点落在多字节字符中间时不得产生非法 UTF-8。
	raw := strings.Repeat("中", 200) // 600 字节，非 JSON
	_, err := ParseAuthResponse([]byte(raw))
	if !errors.Is(err, ErrInvalidAuthResponse) {
		t.Fatalf("err=%v, want ErrInvalidAuthResponse", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("error message is not valid UTF-8: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "中") {
		t.Fatalf("error message must contain the response prefix: %q", err.Error())
	}
}
