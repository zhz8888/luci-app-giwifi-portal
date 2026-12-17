package portal

import "testing"

// 本文件的期望值由 Python html.unescape 现场生成后固化（与 html.parser 属性
// 值反转义行为一致）。唯一例外是 &#x10FFFF;（非字符码点）：Python 解码为空串，
// 标准库 html.UnescapeString 保留该码点，真实登录页不会出现，测试按 Go 行为固化。

// unescapeRefCases 是 HTML 属性反转义等价的参考用例表。
var unescapeRefCases = []struct {
	in   string
	want string
}{
	{"a&amp;b", "a&b"},
	{"a&lt;b&gt;c", "a<b>c"},
	{"&quot;q&quot;", "\"q\""},
	{"a&nbsp;b", "a b"},
	{"&#65;&#x42;", "AB"},
	{"&#x1F600;", "😀"},
	{"&unknown;", "&unknown;"},
	{"&amp", "&"},
	{"&ampx", "&x"},
	{"&&amp;", "&&"},
	{"&", "&"},
	{"a&#;b", "a&#;b"},
	{"&#xD800;", "�"},
	{"&#0;", "�"},
	{"&amp;amp;", "&amp;"},
	{"&lt;input name=x&gt;", "<input name=x>"},
	{"&#x10FFFF;", "􏿿"},
	{"&#x110000;", "�"},
	{"&Aacute;&aacute;", "Áá"},
	{"&notit;", "¬it;"},
	{"&notin;", "∉"},
	{"&copy", "©"},
	{"&copyx", "©x"},
	{"x&y", "x&y"},
	{"&#39;", "'"},
	{"&#x27;", "'"},
	{"&apos;", "'"},
}

// TestUnescapeAttrMatchesPython 验证反转义属性匹配Python 相关行为。
func TestUnescapeAttrMatchesPython(t *testing.T) {
	for _, c := range unescapeRefCases {
		if got := unescapeAttr(c.in); got != c.want {
			t.Fatalf("unescapeAttr(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestUnescapeAttrKeepsPlainText 验证反转义属性保留纯文本相关行为。
func TestUnescapeAttrKeepsPlainText(t *testing.T) {
	for _, s := range []string{"", "plain", "10.50.240.101", "a b"} {
		if got := unescapeAttr(s); got != s {
			t.Fatalf("unescapeAttr(%q) = %q, want unchanged", s, got)
		}
	}
}

// TestParseLoginFormUnescapesAttributeValues 验证解析登录表单UnescapesAttribute值相关行为。
func TestParseLoginFormUnescapesAttributeValues(t *testing.T) {
	page := `<form id="frmLogin"><input name="iv" value="0123456789abcdef">` +
		`<input name="sign" value="a&amp;b&#x2F;c"></form>`
	inputs, _, _, _, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if inputs[1].Value != "a&b/c" {
		t.Fatalf("attribute value not unescaped: %q", inputs[1].Value)
	}
}
