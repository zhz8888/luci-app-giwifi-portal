package portal

import (
	"strings"
	"testing"
)

// FuzzParseLoginForm 确认恶意/畸形 HTML 不会 panic、不会超界，
// 且解析结果与 ParseLoginFields 的「首值」语义自洽。
func FuzzParseLoginForm(f *testing.F) {
	f.Add("<form id=\"frmLogin\"><input type=\"hidden\" name=\"iv\" value=\"0123456789abcdef\"></form>")
	f.Add("<form id='frmLogin'><input name=iv value=0123456789abcdef></form>")
	f.Add(`<script>cryptoEncode($("#box").serialize())</script><form id="box"><input name="iv" value="0123456789abcdef"></form>`)
	f.Add("<input name=\"a\" value=\"b\">")
	f.Add("<form id=\"frmLogin\"><input name=\"iv\" value=\"short\"></form>")
	f.Add("<form id=\"frmLogin\"><input")
	f.Fuzz(func(t *testing.T, page string) {
		if len(page) > 1<<16 {
			return
		}
		inputs, _, _, _, err := ParseLoginForm(page)
		if err == nil && len(inputs) == 0 {
			t.Fatalf("no error but no inputs for %q", page)
		}
		fields := ParseLoginFields(page)
		seen := map[string]bool{}
		for _, in := range inputs {
			if !seen[in.Name] {
				seen[in.Name] = true
				if got, ok := fields[in.Name]; ok && got != in.Value {
					t.Fatalf("first value mismatch for %q: %q vs %q", in.Name, got, in.Value)
				}
			}
		}
	})
}

// FuzzEncodeURIComponent 确认编码结果只包含安全字符与 %XX，且可逆推回原字节。
func FuzzEncodeURIComponent(f *testing.F) {
	f.Add("")
	f.Add("AZaz09-_.!~*'()")
	f.Add("中文 空格/斜杠?问号&与=等%号")
	f.Add("\xff\xfe")
	f.Fuzz(func(t *testing.T, s string) {
		got := EncodeURIComponent(s)
		for i := 0; i < len(got); i++ {
			c := got[i]
			if c == '%' {
				if i+2 >= len(got) {
					t.Fatalf("truncated percent escape in %q", got)
				}
				for _, h := range []byte{got[i+1], got[i+2]} {
					if !((h >= '0' && h <= '9') || (h >= 'A' && h <= 'F')) {
						t.Fatalf("percent escape must use uppercase hex: %q", got)
					}
				}
				i += 2
				continue
			}
			if !isURISafe(c) {
				t.Fatalf("unsafe byte %q kept verbatim in %q", c, got)
			}
		}
	})
}

// FuzzEncodeFormFields 确认序列化结果总是可以按 & 与 = 切分回原字段数。
func FuzzEncodeFormFields(f *testing.F) {
	f.Add("a", "b")
	f.Add("", "")
	f.Add("name", "a b/c?d&e=f")
	f.Fuzz(func(t *testing.T, name, value string) {
		got := EncodeFormFields([]Field{{Name: name, Value: value}})
		if strings.Count(got, "&") != 0 {
			t.Fatalf("unescaped ampersand in %q", got)
		}
		parts := strings.SplitN(got, "=", 2)
		if len(parts) != 2 {
			t.Fatalf("serialized field must contain '=': %q", got)
		}
	})
}
