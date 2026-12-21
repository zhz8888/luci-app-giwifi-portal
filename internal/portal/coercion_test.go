package portal

import (
	"encoding/json"
	"testing"
)

// TestAsNumberAllSupportedKinds 验证宽松数值转换覆盖的 Go 类型、字符串修剪与拒绝分支。
func TestAsNumberAllSupportedKinds(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want float64
		ok   bool
	}{
		{"float64", float64(1.25), 1.25, true},
		{"float32", float32(2.5), 2.5, true},
		{"int", -3, -3, true},
		{"int64", int64(9000), 9000, true},
		{"jsonNumberInt", json.Number("42"), 42, true},
		{"jsonNumberFloat", json.Number("1.5"), 1.5, true},
		{"jsonNumberInvalid", json.Number("not-a-number"), 0, false},
		{"stringIntWithSpace", " 12 ", 12, true},
		{"stringFloat", "-1.5", -1.5, true},
		{"stringEmpty", "   ", 0, false},
		{"stringInvalid", "abc", 0, false},
		{"boolRejected", true, 0, false},
		{"nilRejected", nil, 0, false},
		{"sliceRejected", []int{1}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := asNumber(tc.in)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("asNumber(%#v) = (%v, %v)，期望 (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestAsStrictNumberRejectsStrings 验证严格数值转换只接受 JSON 数值并覆盖失败分支。
func TestAsStrictNumberRejectsStrings(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want float64
		ok   bool
	}{
		{"float64", float64(1.25), 1.25, true},
		{"float32", float32(2.5), 2.5, true},
		{"int", 3, 3, true},
		{"int64", int64(9000), 9000, true},
		{"jsonNumberInt", json.Number("42"), 42, true},
		{"jsonNumberFloat", json.Number("1.5"), 1.5, true},
		{"jsonNumberInvalid", json.Number("bad"), 0, false},
		{"numericStringRejected", "1", 0, false},
		{"boolRejected", true, 0, false},
		{"nilRejected", nil, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := asStrictNumber(tc.in)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("asStrictNumber(%#v) = (%v, %v)，期望 (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestAsIntRequiresIntegralAndRejectsFractional 验证整数转换拒绝非整数小数并传播失败。
func TestAsIntRequiresIntegralAndRejectsFractional(t *testing.T) {
	cases := []struct {
		in       any
		want     int
		ok       bool
		strictOK bool
	}{
		{"2.0", 2, true, false},
		{json.Number("3.0"), 3, true, true},
		{float64(-2.0), -2, true, true},
		{float32(4.0), 4, true, true},
		{int64(7), 7, true, true},
		{"2.9", 0, false, false},
		{json.Number("3.7"), 0, false, false},
		{float64(-2.9), 0, false, false},
		{float32(4.8), 0, false, false},
		{float64(1e20), 0, false, false},
		{"bad", 0, false, false},
		{json.Number("bad"), 0, false, false},
		{true, 0, false, false},
	}
	for _, tc := range cases {
		got, ok := asInt(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("asInt(%#v) = (%d, %v)，期望 (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
		strictGot, strictOK := asStrictInt(tc.in)
		if strictOK != tc.strictOK {
			t.Fatalf("asStrictInt(%#v) ok = %v，期望 %v", tc.in, strictOK, tc.strictOK)
		}
		wantStrict := tc.want
		if !tc.strictOK {
			wantStrict = 0
		}
		if strictGot != wantStrict {
			t.Fatalf("asStrictInt(%#v) = %d，期望 %d", tc.in, strictGot, wantStrict)
		}
	}
}

// TestAsTextAndJSONNumberTextMoreKinds 验证文本格式化对 nil、字符串、布尔、数值与复合类型的处理。
func TestAsTextAndJSONNumberTextMoreKinds(t *testing.T) {
	textCases := []struct {
		name string
		in   any
		want string
		ok   bool
	}{
		{"nil", nil, "", false},
		{"emptyString", "", "", true},
		{"string", "登录成功", "登录成功", true},
		{"jsonNumberInt", json.Number("12"), "12", true},
		{"float64Integer", float64(1234), "1234", true},
		{"float64Fraction", float64(1.5), "1.5", true},
		{"true", true, "True", true},
		{"false", false, "False", true},
		{"fallbackInt", int(7), "7", true},
		{"fallbackSlice", []int{1, 2}, "[1 2]", true},
	}
	for _, tc := range textCases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := asText(tc.in)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("asText(%#v) = (%q, %v)，期望 (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
	numberCases := []struct {
		in   any
		want string
	}{
		{float32(1.5), "1.5"},
		{int64(9000), "9000"},
		{json.Number("1e3"), "1000"},
		{json.Number("not-a-number"), "not-a-number"},
		{[]int{3, 4}, "[3 4]"},
	}
	for _, tc := range numberCases {
		if got := JSONNumberText(tc.in); got != tc.want {
			t.Fatalf("JSONNumberText(%#v) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestHTMLScanHelpersEdgeCases 覆盖 ASCII 忽略大小写搜索、原始文本跳过与标签起始判断的边界。
func TestHTMLScanHelpersEdgeCases(t *testing.T) {
	indexCases := []struct {
		s, sub string
		from   int
		want   int
	}{
		{"prefix <SCRIPT> tail", "script", 0, 8},
		{"aBcD", "Cd", 1, 2},
		{"abc", "z", 0, -1},
		{"abc", "", 2, 2},
		{"abc", "a", -5, 0},
		{"abc", "abcd", 0, -1},
		{"中文ABCdef", "abc", 0, 6},
	}
	for _, tc := range indexCases {
		if got := indexFoldASCII(tc.s, tc.sub, tc.from); got != tc.want {
			t.Fatalf("indexFoldASCII(%q, %q, %d) = %d，期望 %d", tc.s, tc.sub, tc.from, got, tc.want)
		}
	}

	if got := skipRawText("xx</SCRIPT>yy", 0, "script"); got != 11 {
		t.Fatalf("skipRawText 大小写不敏感结束位置 = %d，期望 11", got)
	}
	if got := skipRawText("<script>no end", 0, "script"); got != len("<script>no end") {
		t.Fatalf("缺少结束标签应返回页尾，得到 %d", got)
	}
	if got := skipRawText("abc</script", 0, "script"); got != len("abc</script") {
		t.Fatalf("结束标签缺少 > 应返回页尾，得到 %d", got)
	}

	for _, s := range []string{"<a", "<Z"} {
		if !isTagStart(s) {
			t.Fatalf("isTagStart(%q) 应为 true", s)
		}
	}
	for _, s := range []string{"", "<", "</a", "<1", "<é"} {
		if isTagStart(s) {
			t.Fatalf("isTagStart(%q) 应为 false", s)
		}
	}
}
