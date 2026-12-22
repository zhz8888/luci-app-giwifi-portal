package portal

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestParseAuthResponseModernSuccess 验证解析认证响应现代成功相关行为。
func TestParseAuthResponseModernSuccess(t *testing.T) {
	raw := []byte(`{"data":{"resultCode":1},"info":"登录成功","status":0}`)
	r, err := ParseAuthResponse(raw)
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if !r.OK || !r.HasRC || r.RC != 1 {
		t.Fatalf("OK=%v HasRC=%v RC=%d, want true/true/1", r.OK, r.HasRC, r.RC)
	}
	if r.Info != "登录成功" {
		t.Fatalf("Info=%q", r.Info)
	}
	if string(r.Raw) != string(raw) {
		t.Fatalf("Raw not preserved")
	}
}

// TestParseAuthResponseLegacyStatusSuccess 验证解析认证响应旧式状态成功相关行为。
func TestParseAuthResponseLegacyStatusSuccess(t *testing.T) {
	r, err := ParseAuthResponse([]byte(`{"status":1,"info":"登录成功"}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if !r.OK || !r.HasRC || r.RC != 1 {
		t.Fatalf("OK=%v HasRC=%v RC=%d", r.OK, r.HasRC, r.RC)
	}
}

// TestParseAuthResponseStatusOneOverridesDataRC 验证解析认证响应状态为 1覆盖数据RC 相关行为。
func TestParseAuthResponseStatusOneOverridesDataRC(t *testing.T) {
	r, err := ParseAuthResponse([]byte(`{"data":{"resultCode":2,"reasoncode":43},"status":1}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if !r.OK {
		t.Fatalf("top-level status==1 must make OK true")
	}
	if r.RC != 2 || !r.HasRC {
		t.Fatalf("RC must come from data.resultCode, got %d", r.RC)
	}
}

// TestParseAuthResponseDataInfoFallback 验证解析认证响应数据info 回退相关行为。
func TestParseAuthResponseDataInfoFallback(t *testing.T) {
	r, err := ParseAuthResponse([]byte(`{"data":{"resultCode":2,"info":"data-info"}}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if r.Info != "data-info" {
		t.Fatalf("Info=%q, want data.info fallback", r.Info)
	}
	if r.OK {
		t.Fatalf("rc=2 must not be OK")
	}
}

// TestParseAuthResponseNonObjectData 验证解析认证响应非对象数据相关行为。
func TestParseAuthResponseNonObjectData(t *testing.T) {
	for _, raw := range []string{`{"data":1,"status":1}`, `{"data":null,"status":0}`} {
		r, err := ParseAuthResponse([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if len(r.Data) != 0 {
			t.Fatalf("%s: Data must be empty map, got %v", raw, r.Data)
		}
		if !r.HasRC {
			t.Fatalf("%s: RC must fall back to top-level status", raw)
		}
	}
	r, err := ParseAuthResponse([]byte(`{"data":1,"status":1}`))
	if err != nil || !r.OK || r.RC != 1 {
		t.Fatalf("status-only response: %+v err=%v", r, err)
	}
}

// TestParseAuthResponseNumericStringsAndFloats 验证解析认证响应数值字符串与浮点相关行为。
func TestParseAuthResponseNumericStringsAndFloats(t *testing.T) {
	r, err := ParseAuthResponse([]byte(`{"data":{"resultCode":2,"reasoncode":"43","bindmac":"aa:bb:cc:dd:ee:ff"},"status":0}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if !r.HasRC || r.RC != 2 || !r.HasReasonCode || r.ReasonCode != 43 {
		t.Fatalf("numeric-string reasoncode not handled: %+v", r)
	}
	// resultCode 为字符串时按 Python 语义不算数值，RC 保持缺失。
	rs, err := ParseAuthResponse([]byte(`{"data":{"resultCode":"1"},"status":0}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if rs.HasRC || rs.OK {
		t.Fatalf("string resultCode must not be treated as a number: %+v", rs)
	}
	if r.BindMAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("BindMAC=%q", r.BindMAC)
	}
	r, err = ParseAuthResponse([]byte(`{"data":{"resultCode":2.0,"reasoncode":43.0,"bindmac":123}}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if r.RC != 2 || r.ReasonCode != 43 {
		t.Fatalf("integral float values should remain accepted: %+v", r)
	}
	if r.BindMAC != "123" {
		t.Fatalf("BindMAC=%q, want formatted number", r.BindMAC)
	}
}

// TestParseAuthResponseJSONNumberDecoder 验证解析认证响应JSON 数值解码器相关行为。
func TestParseAuthResponseJSONNumberDecoder(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"data":{"resultCode":2,"reasoncode":43}}`))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := JSONNumberText(v.(map[string]any)["data"].(map[string]any)["reasoncode"]); got != "43" {
		t.Fatalf("JSONNumberText(json.Number) = %q, want 43", got)
	}
}

// TestParseAuthResponseInvalid 验证解析认证响应非法相关行为。
func TestParseAuthResponseInvalid(t *testing.T) {
	cases := []string{"", "not json", "[1,2,3]", "\"str\"", "{broken"}
	for _, raw := range cases {
		_, err := ParseAuthResponse([]byte(raw))
		if !errors.Is(err, ErrInvalidAuthResponse) {
			t.Fatalf("raw=%q: err=%v, want ErrInvalidAuthResponse", raw, err)
		}
	}
	long := strings.Repeat("x", 1000)
	_, err := ParseAuthResponse([]byte(long))
	if err == nil || len(err.Error()) > 300 {
		t.Fatalf("error must contain a bounded snippet, got %v", err)
	}
	if !strings.Contains(err.Error(), long[:50]) {
		t.Fatalf("error must contain the response prefix, got %v", err)
	}
}

// TestParseAuthResponseInvalidUTF8 验证解析认证响应非法UTF-8 相关行为。
func TestParseAuthResponseInvalidUTF8(t *testing.T) {
	raw := append([]byte(`{"data":{"resultCode":2,"info":"`), 0xff, 0xfe)
	raw = append(raw, []byte(`"}}`)...)
	r, err := ParseAuthResponse(raw)
	if err != nil {
		t.Fatalf("invalid UTF-8 must be replaced, got error %v", err)
	}
	if r.RC != 2 {
		t.Fatalf("RC=%d", r.RC)
	}
}

// TestParseAuthResponseEmptyDataFallsBackToStatus 验证解析认证响应空数据回退到 status 相关行为。
func TestParseAuthResponseEmptyDataFallsBackToStatus(t *testing.T) {
	// 参考实现 rc = d.get("resultCode") if d else dec.get("status")：空对象 data 视为假值。
	r, err := ParseAuthResponse([]byte(`{"data":{},"status":2}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if !r.HasRC || r.RC != 2 {
		t.Fatalf("RC must fall back to top-level status for empty data, got %+v", r)
	}
	if len(r.Data) != 0 {
		t.Fatalf("Data must be the empty object, got %v", r.Data)
	}
}

// TestParseAuthResponseMissingRC 验证解析认证响应缺失RC 相关行为。
func TestParseAuthResponseMissingRC(t *testing.T) {
	r, err := ParseAuthResponse([]byte(`{"info":"oops"}`))
	if err != nil {
		t.Fatalf("ParseAuthResponse: %v", err)
	}
	if r.HasRC || r.OK {
		t.Fatalf("missing rc must not be OK: %+v", r)
	}
	if got := r.FailureMessage(); got != "oops" {
		t.Fatalf("FailureMessage() = %q", got)
	}
}

// TestNeedsRebindMatrix 验证需要换绑矩阵相关行为。
func TestNeedsRebindMatrix(t *testing.T) {
	cases := []struct {
		name string
		resp AuthResponse
		want bool
	}{
		{
			name: "rc2_reason43",
			resp: AuthResponse{RC: 2, HasRC: true, ReasonCode: 43, HasReasonCode: true},
			want: true,
		},
		{
			name: "bind_hint_without_reasoncode",
			resp: AuthResponse{Info: "该账号已绑定过其他同类型设备，是否重新绑定至当前设备？"},
			want: true,
		},
		{
			name: "bind_hint_with_43",
			resp: AuthResponse{Info: "请重新绑定设备", ReasonCode: 43, HasReasonCode: true},
			want: true,
		},
		{
			name: "bind_hint_reason41_phone",
			resp: AuthResponse{Info: "需要先绑定手机号", ReasonCode: 41, HasReasonCode: true},
			want: false,
		},
		{
			name: "bind_hint_reason27",
			resp: AuthResponse{Info: "请绑定后重试", ReasonCode: 27, HasReasonCode: true},
			want: false,
		},
		{
			name: "bind_hint_reason32",
			resp: AuthResponse{Info: "请绑定后重试", ReasonCode: 32, HasReasonCode: true},
			want: false,
		},
		{
			name: "bind_hint_reason40",
			resp: AuthResponse{Info: "请绑定后重试", ReasonCode: 40, HasReasonCode: true},
			want: false,
		},
		{
			name: "bind_hint_reason55",
			resp: AuthResponse{Info: "终端共享热点，请绑定后重试", ReasonCode: 55, HasReasonCode: true},
			want: false,
		},
		{
			name: "bind_hint_reason1",
			resp: AuthResponse{Info: "请绑定后重试", ReasonCode: 1, HasReasonCode: true},
			want: false,
		},
		{
			name: "banned_word_wins",
			resp: AuthResponse{Info: "账号已被封禁，设备数超限", RC: 2, HasRC: true, ReasonCode: 43, HasReasonCode: true},
			want: false,
		},
		{
			name: "banned_hotspot_wins_over_rc43",
			resp: AuthResponse{Info: "检测到热点共享，15分钟内请勿重试", RC: 2, HasRC: true, ReasonCode: 43, HasReasonCode: true},
			want: false,
		},
		{
			name: "banned_freeze",
			resp: AuthResponse{Info: "该账号被冻结，请解绑", RC: 2, HasRC: true},
			want: false,
		},
		{
			name: "plain_failure",
			resp: AuthResponse{Info: "账号或密码错误", RC: 1, HasRC: true},
			want: false,
		},
		{
			name: "rc2_without_reasoncode",
			resp: AuthResponse{RC: 2, HasRC: true, Info: "登录失败"},
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.resp.NeedsRebind(); got != c.want {
				t.Fatalf("NeedsRebind() = %v, want %v (resp=%+v)", got, c.want, c.resp)
			}
		})
	}
}

// TestShouldAutoRebind 验证应自动换绑相关行为。
func TestShouldAutoRebind(t *testing.T) {
	r := AuthResponse{RC: 2, HasRC: true, ReasonCode: 43, HasReasonCode: true}
	if r.ShouldAutoRebind(false) {
		t.Fatalf("auto_rebind=0 must not trigger rebind")
	}
	if !r.ShouldAutoRebind(true) {
		t.Fatalf("auto_rebind=1 must trigger rebind")
	}
	plain := AuthResponse{Info: "账号或密码错误", RC: 1, HasRC: true}
	if plain.ShouldAutoRebind(true) {
		t.Fatalf("plain failure must not trigger rebind")
	}
}

// TestLooksLikeBindHint 验证看似绑定提示相关行为。
func TestLooksLikeBindHint(t *testing.T) {
	bindHints := []string{
		"该账号已绑定过其他同类型设备，是否重新绑定至当前设备？",
		"设备数已达上限",
		"当前终端超限",
		"在线数已满",
		"please REBIND your device",
		"device bind required",
		"force replace needed",
		"kick old device",
	}
	for _, s := range bindHints {
		if !LooksLikeBindHint(s) {
			t.Fatalf("LooksLikeBindHint(%q) = false, want true", s)
		}
	}
	banHints := []string{
		"账号已被封禁", "账号被冻结", "账号已停用", "该功能禁用", "违规使用",
		"已拉黑", "黑名单", "收到投诉", "异常使用", "限制使用", "触发风控",
		"请勿使用热点", "请等待15分钟",
	}
	for _, s := range banHints {
		if LooksLikeBindHint(s) {
			t.Fatalf("LooksLikeBindHint(%q) = true, want false (ban hint)", s)
		}
	}
	if LooksLikeBindHint("") || LooksLikeBindHint("账号或密码错误") {
		t.Fatalf("unrelated text must not look like a bind hint")
	}
}

// TestFailureMessage 验证失败消息相关行为。
func TestFailureMessage(t *testing.T) {
	cases := []struct {
		name string
		resp AuthResponse
		want string
	}{
		{
			name: "reasoncode_with_info",
			resp: AuthResponse{Info: "需要先绑定手机号", RC: 2, HasRC: true, ReasonCode: 41, HasReasonCode: true},
			want: "需要先绑定手机号 (reasoncode=41: Please bind a mobile phone number first)",
		},
		{
			name: "reasoncode_without_info",
			resp: AuthResponse{RC: 2, HasRC: true, ReasonCode: 43, HasReasonCode: true},
			want: "Login failed: resultCode=2 (reasoncode=43: The device MAC needs to be rebound)",
		},
		{
			name: "unknown_reasoncode_with_info",
			resp: AuthResponse{Info: "未知错误", RC: 9, HasRC: true, ReasonCode: 999, HasReasonCode: true},
			want: "未知错误",
		},
		{
			name: "info_only",
			resp: AuthResponse{Info: "登录过于频繁", RC: 0},
			want: "登录过于频繁",
		},
		{
			name: "rc_only",
			resp: AuthResponse{RC: 1, HasRC: true},
			want: "Login failed: resultCode=1",
		},
		{
			name: "empty_response",
			resp: AuthResponse{},
			want: "Login failed: resultCode=None",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.resp.FailureMessage(); got != c.want {
				t.Fatalf("FailureMessage() = %q, want %q", got, c.want)
			}
		})
	}
}

// TestReasonCodeMeaning 验证原因码含义相关行为。
func TestReasonCodeMeaning(t *testing.T) {
	want := map[int]string{
		1:  "Authentication rejected (invalid account or password)",
		27: "Incorrect password; please log in again",
		32: "No password is set for this account yet",
		40: "Please complete your personal information first",
		41: "Please bind a mobile phone number first",
		43: "The device MAC needs to be rebound",
		55: "Hotspot/tethering risk control triggered; wait before retrying",
	}
	for code, meaning := range want {
		got, ok := ReasonCodeMeaning(code)
		if !ok || got != meaning {
			t.Fatalf("ReasonCodeMeaning(%d) = %q,%v want %q", code, got, ok, meaning)
		}
	}
	if _, ok := ReasonCodeMeaning(999); ok {
		t.Fatalf("unknown reasoncode must report ok=false")
	}
}

// TestParseQueryAuthState 验证解析查询认证状态相关行为。
func TestParseQueryAuthState(t *testing.T) {
	online, ot, err := ParseQueryAuthState([]byte(`{"data":{"resultCode":0,"data":{"authState":2,"onlineTime":1234}},"info":"","status":1}`))
	if err != nil {
		t.Fatalf("ParseQueryAuthState: %v", err)
	}
	if !online || ot == nil || *ot != 1234 {
		t.Fatalf("online=%v ot=%v", online, ot)
	}
	online, ot, err = ParseQueryAuthState([]byte(`{"data":{"resultCode":0},"info":"","status":0}`))
	if err != nil || online || ot != nil {
		t.Fatalf("offline: online=%v ot=%v err=%v", online, ot, err)
	}
	online, ot, err = ParseQueryAuthState([]byte(`{"status":1}`))
	if err != nil || !online || ot != nil {
		t.Fatalf("no onlineTime: online=%v ot=%v err=%v", online, ot, err)
	}
	online, ot, err = ParseQueryAuthState([]byte(`{"status":1,"data":{"data":{"onlineTime":0}}}`))
	if err != nil || !online || ot == nil || *ot != 0 {
		t.Fatalf("zero onlineTime: online=%v ot=%v err=%v", online, ot, err)
	}
	online, ot, err = ParseQueryAuthState([]byte(`{"status":1,"data":{"data":{"onlineTime":-5}}}`))
	if err != nil || !online || ot != nil {
		t.Fatalf("negative onlineTime must be ignored: online=%v ot=%v err=%v", online, ot, err)
	}
	if _, _, err := ParseQueryAuthState([]byte("not json")); !errors.Is(err, ErrInvalidAuthResponse) {
		t.Fatalf("non-JSON err=%v, want ErrInvalidAuthResponse", err)
	}
	if _, _, err := ParseQueryAuthState([]byte("[]")); !errors.Is(err, ErrInvalidAuthResponse) {
		t.Fatalf("non-object err=%v, want ErrInvalidAuthResponse", err)
	}
}

// TestParseLogoutResponse 验证解析注销Response相关行为。
func TestParseLogoutResponse(t *testing.T) {
	ok, msg, err := ParseLogoutResponse([]byte(`{"status":1,"info":"已下线"}`))
	if err != nil || !ok || msg != "" {
		t.Fatalf("ok=%v msg=%q err=%v", ok, msg, err)
	}
	ok, msg, err = ParseLogoutResponse([]byte(`{"status":0,"info":"注销失败"}`))
	if err != nil || ok || msg != "注销失败" {
		t.Fatalf("ok=%v msg=%q err=%v", ok, msg, err)
	}
	ok, msg, err = ParseLogoutResponse([]byte(`{"status":0}`))
	if err != nil || ok || msg != "status=0" {
		t.Fatalf("missing info: ok=%v msg=%q err=%v", ok, msg, err)
	}
	ok, msg, err = ParseLogoutResponse([]byte(`{}`))
	if err != nil || ok || msg != "status=None" {
		t.Fatalf("missing status: ok=%v msg=%q err=%v", ok, msg, err)
	}
	if _, _, err := ParseLogoutResponse([]byte("<html>")); !errors.Is(err, ErrInvalidAuthResponse) {
		t.Fatalf("non-JSON err=%v", err)
	}
}

// TestParseRebindResponse 验证解析换绑Response相关行为。
func TestParseRebindResponse(t *testing.T) {
	ok, info, data, err := ParseRebindResponse([]byte(`{"data":1,"info":"已绑定成功,请重新点击认证","status":1}`))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if info != "已绑定成功,请重新点击认证" {
		t.Fatalf("info=%q", info)
	}
	if JSONNumberText(data) != "1" {
		t.Fatalf("data=%v", data)
	}
	ok, _, _, err = ParseRebindResponse([]byte(`{"data":1,"status":0}`))
	if err != nil || !ok {
		t.Fatalf("data==1 must count as success: ok=%v err=%v", ok, err)
	}
	ok, _, _, err = ParseRebindResponse([]byte(`{"data":"1","status":0}`))
	if err != nil || ok {
		t.Fatalf("string \"1\" must not count as success: ok=%v err=%v", ok, err)
	}
	ok, _, _, err = ParseRebindResponse([]byte(`{"status":0,"data":0}`))
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if _, _, _, err := ParseRebindResponse([]byte("oops")); !errors.Is(err, ErrInvalidAuthResponse) {
		t.Fatalf("non-JSON err=%v", err)
	}
}

// TestJSONNumberText 验证JSON 数值文本相关行为。
func TestJSONNumberText(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, "None"},
		{true, "True"},
		{false, "False"},
		{float64(1234), "1234"},
		{float64(0), "0"},
		{float64(-7), "-7"},
		{float64(1.5), "1.5"},
		{json.Number("43"), "43"},
		{json.Number("1.5"), "1.5"},
		{"text", "text"},
		{42, "42"},
	}
	for _, c := range cases {
		if got := JSONNumberText(c.in); got != c.want {
			t.Fatalf("JSONNumberText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestParseResponsesRejectFractionalStatus 验证小数 status/resultCode/reasoncode 不再被截断误判。
func TestParseResponsesRejectFractionalStatus(t *testing.T) {
	if r, err := ParseAuthResponse([]byte(`{"status":1.9,"info":"x"}`)); err != nil || r.OK {
		t.Fatalf("status=1.9 不应认证成功: %+v err=%v", r, err)
	}
	if r, err := ParseAuthResponse([]byte(`{"data":{"resultCode":1.5},"status":0}`)); err != nil || r.OK || r.HasRC {
		t.Fatalf("resultCode=1.5 不应成功: %+v err=%v", r, err)
	}
	r, err := ParseAuthResponse([]byte(`{"data":{"resultCode":2,"reasoncode":43.9,"bindmac":"aa"},"info":"设备异常"}`))
	if err != nil || r.HasReasonCode || r.NeedsRebind() {
		t.Fatalf("reasoncode=43.9 不应触发换绑: %+v err=%v", r, err)
	}
	if online, _, err := ParseQueryAuthState([]byte(`{"status":1.2}`)); err != nil || online {
		t.Fatalf("status=1.2 不应在线: online=%v err=%v", online, err)
	}
	if ok, _, _ := ParseLogoutResponse([]byte(`{"status":1.1}`)); ok {
		t.Fatal("status=1.1 不应注销成功")
	}
	if ok, _, _, _ := ParseRebindResponse([]byte(`{"status":1.9}`)); ok {
		t.Fatal("status=1.9 不应换绑成功")
	}
}
