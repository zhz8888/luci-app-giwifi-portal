package portal

import "testing"

// TestEncodeURIComponentMatchesPython 验证编码URI 组件匹配Python 相关行为。
func TestEncodeURIComponentMatchesPython(t *testing.T) {
	for _, c := range uriRefCases {
		if got := EncodeURIComponent(c.in); got != c.uri {
			t.Fatalf("EncodeURIComponent(%q) = %q, want %q", c.in, got, c.uri)
		}
		if got := QueryEscape(c.in); got != c.qs {
			t.Fatalf("QueryEscape(%q) = %q, want %q", c.in, got, c.qs)
		}
	}
}

// TestEncodeURIComponentSafeCharacters 验证编码URI 组件安全字符相关行为。
func TestEncodeURIComponentSafeCharacters(t *testing.T) {
	const safe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	if got := EncodeURIComponent(safe); got != safe {
		t.Fatalf("safe characters must be kept verbatim, got %q", got)
	}
	// 单字符边界：每个不安全字符都必须转成大写 %XX。
	cases := map[byte]string{
		' ': "%20", '+': "%2B", '/': "%2F", '?': "%3F", '#': "%23",
		'&': "%26", '=': "%3D", '%': "%25", '"': "%22", '<': "%3C",
		'>': "%3E", '\\': "%5C", '\n': "%0A", '\t': "%09", '@': "%40",
		':': "%3A", ';': "%3B", ',': "%2C", '$': "%24", '[': "%5B",
	}
	for in, want := range cases {
		if got := EncodeURIComponent(string(in)); got != want {
			t.Fatalf("EncodeURIComponent(%q) = %q, want %q", string(in), got, want)
		}
	}
}

// TestQueryEscapePlusAndTilde 验证查询转义加号与波浪号相关行为。
func TestQueryEscapePlusAndTilde(t *testing.T) {
	if got := QueryEscape("a b"); got != "a+b" {
		t.Fatalf("space must become '+', got %q", got)
	}
	if got := QueryEscape("~"); got != "~" {
		t.Fatalf("tilde must stay unescaped in quote_plus, got %q", got)
	}
	if got := QueryEscape("'"); got != "%27" {
		t.Fatalf("quote must be escaped in quote_plus, got %q", got)
	}
}

// TestEncodeFormFieldsMatchesPython 验证编码表单字段匹配Python 相关行为。
func TestEncodeFormFieldsMatchesPython(t *testing.T) {
	for _, c := range formEncodeRefCases {
		if got := EncodeFormFields(c.fields); got != c.want {
			t.Fatalf("%s: EncodeFormFields = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestEncodeFormFieldsPreservesOrder 验证编码表单字段保持顺序相关行为。
func TestEncodeFormFieldsPreservesOrder(t *testing.T) {
	fields := []Field{
		{Name: "z", Value: "1"},
		{Name: "a", Value: "2"},
		{Name: "m", Value: "3"},
	}
	if got, want := EncodeFormFields(fields), "z=1&a=2&m=3"; got != want {
		t.Fatalf("order not preserved: got %q, want %q", got, want)
	}
}

// TestEncodeAuthBody 验证编码认证请求体相关行为。
func TestEncodeAuthBody(t *testing.T) {
	if got := EncodeAuthBody("QUJD+/==", refIV); got != authBodyRefWant {
		t.Fatalf("EncodeAuthBody = %q, want %q", got, authBodyRefWant)
	}
}
