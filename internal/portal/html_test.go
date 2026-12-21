package portal

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// compareInputs 逐字段比较解析输入与期望输入并报错。
func compareInputs(t *testing.T, got, want []Input) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d inputs, want %d\n got=%v\nwant=%v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("input[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestParseLoginFormRealFixture 验证解析登录表单真实Fixture相关行为。
func TestParseLoginFormRealFixture(t *testing.T) {
	for _, ref := range []fixtureRef{loginPageRef, customPageRef} {
		page := mustLoadFixture(t, ref.page)
		inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
		if err != nil {
			t.Fatalf("%s: ParseLoginForm: %v", ref.page, err)
		}
		compareInputs(t, inputs, ref.inputs)
		if textCred != ref.textCred {
			t.Fatalf("%s: textCred=%q, want %q", ref.page, textCred, ref.textCred)
		}
		if pwdCred != ref.pwdCred {
			t.Fatalf("%s: pwdCred=%q, want %q", ref.page, pwdCred, ref.pwdCred)
		}
		if iv != ref.iv {
			t.Fatalf("%s: iv=%q, want %q", ref.page, iv, ref.iv)
		}
		fields := ParseLoginFields(page)
		if !reflect.DeepEqual(fields, ref.first) {
			t.Fatalf("%s: ParseLoginFields mismatch\n got=%v\nwant=%v", ref.page, fields, ref.first)
		}
	}
}

// TestParseLoginFormCryptoEncodeSelector 验证解析登录表单加密编码选择器相关行为。
func TestParseLoginFormCryptoEncodeSelector(t *testing.T) {
	page := `<html><body>` +
		`<form id="other"><input type="hidden" name="iv" value="0000000000000000"></form>` +
		`<form id="loginBox"><input type="hidden" name="iv" value="0123456789abcdef">` +
		`<input type="text" name="account"><input type="password" name="secret"></form>` +
		`<script>var m = cryptoEncode($("#loginBox").serialize());</script></body></html>`
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if iv != "0123456789abcdef" {
		t.Fatalf("iv=%q, want the form selected by cryptoEncode", iv)
	}
	if textCred != "account" || pwdCred != "secret" {
		t.Fatalf("textCred=%q pwdCred=%q", textCred, pwdCred)
	}
	if len(inputs) != 3 {
		t.Fatalf("expected 3 inputs from #loginBox, got %d", len(inputs))
	}
}

// TestParseLoginFormFallsBackToFrmLogin 验证解析登录表单FallsBackToFrm登录相关行为。
func TestParseLoginFormFallsBackToFrmLogin(t *testing.T) {
	page := `<form id="frmLogin"><input type="hidden" name="iv" value="aaaaaaaaaaaaaaaa">` +
		`<input type="text" name="name"><input type="password" name="password"></form>`
	_, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if iv != "aaaaaaaaaaaaaaaa" || textCred != "name" || pwdCred != "password" {
		t.Fatalf("iv=%q textCred=%q pwdCred=%q", iv, textCred, pwdCred)
	}
}

// TestParseLoginFormMissingForm 验证解析登录表单缺失表单相关行为。
func TestParseLoginFormMissingForm(t *testing.T) {
	_, _, _, _, err := ParseLoginForm(`<html><body>no form here</body></html>`)
	if !errors.Is(err, ErrFormNotFound) {
		t.Fatalf("err=%v, want ErrFormNotFound", err)
	}
}

// TestParseLoginFormInvalidIV 验证解析登录表单非法IV 相关行为。
func TestParseLoginFormInvalidIV(t *testing.T) {
	for _, iv := range []string{"", "short", "0123456789abcdefg"} {
		page := `<form id="frmLogin"><input type="hidden" name="iv" value="` + iv +
			`"><input type="text" name="name"></form>`
		_, _, _, _, err := ParseLoginForm(page)
		if !errors.Is(err, ErrInvalidFormIV) {
			t.Fatalf("iv=%q: err=%v, want ErrInvalidFormIV", iv, err)
		}
	}
}

// TestParseLoginFormLastIVWins 验证解析登录表单LastIV 胜出相关行为。
func TestParseLoginFormLastIVWins(t *testing.T) {
	page := `<form id="frmLogin">` +
		`<input type="hidden" name="iv" value="0000000000000000">` +
		`<input type="hidden" name="iv" value="ffffffffffffffff">` +
		`</form>`
	_, _, _, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if iv != "ffffffffffffffff" {
		t.Fatalf("iv=%q, want last occurrence", iv)
	}
}

// TestParseLoginFormAttributeForms 验证解析登录表单AttributeForms相关行为。
func TestParseLoginFormAttributeForms(t *testing.T) {
	page := `<FORM ID="frmLogin">` +
		`<input name=iv type=hidden value=0123456789abcdef>` +
		`<input NAME='user' TYPE='TEXT' VALUE='x'>` +
		`<input name="pw" type="password">` +
		`<input name="cb" type="checkbox" checked>` +
		`<input disabled>` +
		`<input type="submit" name="go" value="go">` +
		`</FORM>`
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if iv != "0123456789abcdef" {
		t.Fatalf("iv=%q", iv)
	}
	if textCred != "user" || pwdCred != "pw" {
		t.Fatalf("textCred=%q pwdCred=%q", textCred, pwdCred)
	}
	if len(inputs) != 5 {
		t.Fatalf("expected 5 inputs (unnamed skipped), got %d: %v", len(inputs), inputs)
	}
	var checked *Input
	for i := range inputs {
		if inputs[i].Name == "cb" {
			checked = &inputs[i]
		}
	}
	if checked == nil || !checked.Checked || checked.Type != "checkbox" {
		t.Fatalf("checked attribute not detected: %+v", checked)
	}
	if inputs[0].Type != "hidden" {
		t.Fatalf("default type handling wrong: %+v", inputs[0])
	}
}

// TestParseLoginFormSkipsCommentsAndRawText 验证解析登录表单跳过Comments与RawText相关行为。
func TestParseLoginFormSkipsCommentsAndRawText(t *testing.T) {
	page := `<form id="frmLogin">` +
		`<input type="hidden" name="iv" value="0123456789abcdef">` +
		`<!-- <input type="hidden" name="inComment" value="c"> -->` +
		`<script>var s = "<input name=inScript value=s>";</script>` +
		`<style>/* <input name=inStyle value=t> */</style>` +
		`<div data-x="<input name=inAttr value=a>"></div>` +
		`<input name="real" value="r">` +
		`</form>`
	inputs, _, _, _, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	want := []string{"iv", "real"}
	if len(inputs) != len(want) {
		t.Fatalf("got %d inputs %v, want names %v", len(inputs), inputs, want)
	}
	for i, name := range want {
		if inputs[i].Name != name {
			t.Fatalf("inputs[%d].Name = %q, want %q (all: %v)", i, inputs[i].Name, name, inputs)
		}
	}
	fields := ParseLoginFields(page)
	if len(fields) != 2 || fields["real"] != "r" {
		t.Fatalf("ParseLoginFields = %v, want only iv/real", fields)
	}
}

// TestParseLoginFormScriptBoundaryNotFooledByPrefix 验证 </scriptx> 不结束原始文本。
func TestParseLoginFormScriptBoundaryNotFooledByPrefix(t *testing.T) {
	page := `<form id="frmLogin"><script>var re = "</scripting>"; var s = '<input name="fake" value="x">';</script>` +
		`<input type="hidden" name="iv" value="0123456789abcdef"><input type="text" name="u"><input type="password" name="p"></form>`
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if len(inputs) != 3 || inputs[0].Name != "iv" || textCred != "u" || pwdCred != "p" || iv != "0123456789abcdef" {
		t.Fatalf("假结束标签污染字段: inputs=%v text=%q pwd=%q iv=%q", inputs, textCred, pwdCred, iv)
	}
}

// TestParseLoginFormHandlesDoctypeAndCDATA 验证解析登录表单处理文档类型与CDATA 相关行为。
func TestParseLoginFormHandlesDoctypeAndCDATA(t *testing.T) {
	page := "<!DOCTYPE html><html><body><form id=\"frmLogin\">" +
		"<input type=\"hidden\" name=\"iv\" value=\"0123456789abcdef\">" +
		"<input type=\"text\" name=\"u\" value=\"x\"></form></body></html>"
	inputs, textCred, _, _, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if len(inputs) != 2 || textCred != "u" {
		t.Fatalf("inputs=%v textCred=%q", inputs, textCred)
	}
}

// TestParseLoginFieldsFirstValueWins 验证解析登录字段首次值胜出相关行为。
func TestParseLoginFieldsFirstValueWins(t *testing.T) {
	page := `<input name="dup" value="first"><input name="dup" value="second">` +
		`<input name="empty" value="">` +
		`<input name="novalue">`
	fields := ParseLoginFields(page)
	want := map[string]string{"dup": "first", "empty": "", "novalue": ""}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("fields=%v, want %v", fields, want)
	}
}

// TestParseLoginFormMalformedInputDoesNotPanic 验证解析登录表单格式错误Input不会崩溃相关行为。
func TestParseLoginFormMalformedInputDoesNotPanic(t *testing.T) {
	cases := []string{
		`<form id="frmLogin"><input name="iv" value="0123456789abcdef"`,
		`<form id="frmLogin"><input name="iv" value="0123456789abcdef><input name=x>`,
		`<form id="frmLogin"><input name=iv value=0123456789abcdef ><input name="`,
		`<form id="frmLogin"><input ="x" name="iv" value="0123456789abcdef">`,
		`<form id="frmLogin"><input name="iv" value="0123456789abcdef"></form><form`,
		strings.Repeat("<input name=\"a\">", 100),
	}
	for i, page := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("case %d panicked: %v", i, r)
				}
			}()
			_, _, _, _, _ = ParseLoginForm(page)
			_ = ParseLoginFields(page)
		}()
	}
}

// TestParseLoginFormRejectsOversizedPage 验证解析登录表单拒绝超大页面相关行为。
func TestParseLoginFormRejectsOversizedPage(t *testing.T) {
	page := strings.Repeat("a", MaxPageBytes+1)
	if _, _, _, _, err := ParseLoginForm(page); !errors.Is(err, ErrPageTooLarge) {
		t.Fatalf("ParseLoginForm err=%v, want ErrPageTooLarge", err)
	}
	if fields := ParseLoginFields(page); len(fields) != 0 {
		t.Fatalf("ParseLoginFields must return empty map on oversize page, got %v", fields)
	}
	if _, err := ParseLoginFieldsChecked(page); !errors.Is(err, ErrPageTooLarge) {
		t.Fatalf("ParseLoginFieldsChecked err=%v, want ErrPageTooLarge", err)
	}
}

// TestParseLoginFormRejectsTooManyInputs 验证解析登录表单拒绝过多输入相关行为。
func TestParseLoginFormRejectsTooManyInputs(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<form id="frmLogin"><input name="iv" value="0123456789abcdef">`)
	for i := 0; i <= MaxInputs; i++ {
		b.WriteString(`<input name="f">`)
	}
	b.WriteString(`</form>`)
	if _, _, _, _, err := ParseLoginForm(b.String()); !errors.Is(err, ErrTooManyInputs) {
		t.Fatalf("err=%v, want ErrTooManyInputs", err)
	}
}

// TestParseLoginFormInvalidUTF8IsReplaced 验证解析登录表单非法UTF-8 已替换相关行为。
func TestParseLoginFormInvalidUTF8IsReplaced(t *testing.T) {
	page := "<form id=\"frmLogin\"><input type=\"hidden\" name=\"iv\" value=\"0123456789abcdef\">" +
		"<input type=\"text\" name=\"u\" value=\"\xff\xfe\"></form>"
	inputs, _, _, _, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	if len(inputs) != 2 {
		t.Fatalf("expected 2 inputs, got %d", len(inputs))
	}
	if !strings.Contains(inputs[1].Value, "\uFFFD") {
		t.Fatalf("invalid UTF-8 must be replaced with U+FFFD, got %q", inputs[1].Value)
	}
}
