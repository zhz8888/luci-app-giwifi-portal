package portal

import (
	"strings"
	"testing"
)

// loadLoginInputs 从参考登录页夹具加载表单输入列表。
func loadLoginInputs(t *testing.T) ([]Input, string, string, string) {
	t.Helper()
	page := mustLoadFixture(t, loginPageRef.page)
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	return inputs, textCred, pwdCred, iv
}

// TestBuildFormPlaintextMatchesPython 验证构建表单明文匹配Python 相关行为。
func TestBuildFormPlaintextMatchesPython(t *testing.T) {
	inputs, textCred, pwdCred, _ := loadLoginInputs(t)
	got := BuildFormPlaintext(inputs, textCred, pwdCred, refUsername, refPassword, refLocalMAC, "")
	if got != loginPlainRef {
		t.Fatalf("plaintext mismatch\n got=%s\nwant=%s", got, loginPlainRef)
	}
}

// TestBuildFormPlaintextUsesBindMAC 验证构建表单明文使用绑定 MAC 相关行为。
func TestBuildFormPlaintextUsesBindMAC(t *testing.T) {
	inputs, textCred, pwdCred, _ := loadLoginInputs(t)
	got := BuildFormPlaintext(inputs, textCred, pwdCred, refUsername, refPassword, refLocalMAC, refBindMAC)
	if got != bindPlainRef {
		t.Fatalf("plaintext mismatch\n got=%s\nwant=%s", got, bindPlainRef)
	}
	if !strings.Contains(got, "userMac=aa%3Abb%3Acc%3Add%3Aee%3Aff") {
		t.Fatalf("userMac must use the bind MAC, got %s", got)
	}
}

// TestBuildFormPlaintextCustomPage 验证构建表单明文自定义页面相关行为。
func TestBuildFormPlaintextCustomPage(t *testing.T) {
	page := mustLoadFixture(t, customPageRef.page)
	inputs, textCred, pwdCred, _, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	got := BuildFormPlaintext(inputs, textCred, pwdCred, "u ser", "pw", refLocalMAC, "")
	if got != customPlainRef {
		t.Fatalf("plaintext mismatch\n got=%s\nwant=%s", got, customPlainRef)
	}
}

// TestBuildFormPlaintextSignDoubleEncoded 验证构建表单明文sign 双重编码相关行为。
func TestBuildFormPlaintextSignDoubleEncoded(t *testing.T) {
	inputs, textCred, pwdCred, _ := loadLoginInputs(t)
	got := BuildFormPlaintext(inputs, textCred, pwdCred, refUsername, refPassword, refLocalMAC, "")
	if !strings.Contains(got, "sign=a1b2c3%252Fd4e5%252Bf6%253D%253D") {
		t.Fatalf("sign must be double encoded (%%2F -> %%252F), got %s", got)
	}
	if strings.Contains(got, "sign=a1b2c3%2Fd4e5") {
		t.Fatalf("sign must not keep single-encoded %%2F: %s", got)
	}
}

// TestBuildFormPlaintextSkipsAndOverrides 验证构建表单明文跳过与覆盖相关行为。
func TestBuildFormPlaintextSkipsAndOverrides(t *testing.T) {
	inputs := []Input{
		{Name: "iv", Value: "0123456789abcdef", Type: "hidden"},
		{Name: "button", Value: "b", Type: "button"},
		{Name: "submit", Value: "s", Type: "submit"},
		{Name: "reset", Value: "r", Type: "reset"},
		{Name: "image", Value: "i", Type: "image"},
		{Name: "unchecked", Value: "0", Type: "checkbox"},
		{Name: "uncheckedRadio", Value: "0", Type: "radio"},
		{Name: "checked", Value: "1", Type: "checkbox", Checked: true},
		{Name: "account", Value: "from-page", Type: "text"},
		{Name: "secret", Value: "from-page", Type: "password"},
		{Name: "userMac", Value: "from-page", Type: "hidden"},
		{Name: "other", Value: "keep me", Type: "hidden"},
	}
	got := BuildFormPlaintext(inputs, "account", "secret", "user1", "p w", "11:22:33:44:55:66", "")
	want := "iv=0123456789abcdef&checked=1&account=user1&secret=p%20w&userMac=11%3A22%3A33%3A44%3A55%3A66&other=keep%20me"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestBuildFormPlaintextEmptyPasswordFieldNotDropped 验证构建表单明文空密码字段不丢弃相关行为。
func TestBuildFormPlaintextEmptyPasswordFieldNotDropped(t *testing.T) {
	inputs := []Input{
		{Name: "name", Value: "", Type: "text"},
		{Name: "password", Value: "", Type: "password"},
	}
	got := BuildFormPlaintext(inputs, "name", "password", "u", "", "", "")
	if got != "name=u&password=" {
		t.Fatalf("got %q", got)
	}
}

// TestEncryptFormReference 验证加密表单参考相关行为。
func TestEncryptFormReference(t *testing.T) {
	page := mustLoadFixture(t, customPageRef.page)
	inputs, textCred, pwdCred, iv, err := ParseLoginForm(page)
	if err != nil {
		t.Fatalf("ParseLoginForm: %v", err)
	}
	data, err := EncryptForm(inputs, textCred, pwdCred, "u ser", "pw", refLocalMAC, "", iv)
	if err != nil {
		t.Fatalf("EncryptForm: %v", err)
	}
	if data != customDataRef {
		t.Fatalf("data mismatch\n got=%s\nwant=%s", data, customDataRef)
	}
}

// TestUserAgentPresets 验证用户代理预设相关行为。
func TestUserAgentPresets(t *testing.T) {
	cases := []struct {
		deviceType string
		custom     string
		want       string
	}{
		{"windows", "", uaWindowsRef},
		{"ipad", "", uaIPadRef},
		{"iphone", "", uaIPhoneRef},
		{"android", "", uaAndroidRef},
		{"Windows", "", uaWindowsRef},
		{"ANDROID", "", uaAndroidRef},
		{"unknown-device", "", uaWindowsRef},
		{"", "", uaWindowsRef},
		{"android", "custom-ua/1.0", "custom-ua/1.0"},
		{"", "custom-ua/1.0", "custom-ua/1.0"},
	}
	for _, c := range cases {
		if got := UserAgent(c.deviceType, c.custom); got != c.want {
			t.Fatalf("UserAgent(%q, %q) = %q, want %q", c.deviceType, c.custom, got, c.want)
		}
	}
}

// TestUAPresetsComplete 验证UA 预设完整相关行为。
func TestUAPresetsComplete(t *testing.T) {
	want := map[string]string{
		"windows": uaWindowsRef,
		"ipad":    uaIPadRef,
		"iphone":  uaIPhoneRef,
		"android": uaAndroidRef,
	}
	if len(UAPresets) != len(want) {
		t.Fatalf("UAPresets has %d entries, want %d", len(UAPresets), len(want))
	}
	for k, v := range want {
		if UAPresets[k] != v {
			t.Fatalf("UAPresets[%q] = %q, want %q", k, UAPresets[k], v)
		}
	}
}

// TestLoginPathConstant 验证登录路径常量相关行为。
func TestLoginPathConstant(t *testing.T) {
	const want = "/gportal/web/login?has_reload=1&pagetype=login&logintype=1"
	if LoginPath != want {
		t.Fatalf("LoginPath = %q, want %q", LoginPath, want)
	}
}
