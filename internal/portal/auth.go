package portal

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxErrorSnippet 是错误信息里保留的原始响应字节数（与参考实现 raw[:200] 一致）。
const maxErrorSnippet = 200

// BindHints 是 Portal 返回的绑定/换绑/设备数超限类提示关键词（小写匹配），
// 命中且不含封禁词时触发自动换绑。完整移植自参考实现 _BIND_HINTS。
// 这些词用于识别 Portal 原始中文 info，属于外部协议数据，不参与日志文案英文化。
var BindHints = []string{
	"绑定", "换绑", "设备数", "终端", "超限", "已满",
	"在线数", "rebind", "bind", "force", "replace", "kick",
}

// BanHints 是封禁/停用/风控类提示关键词。出现时绝不触发自动换绑。
// 完整移植自参考实现 _BAN_HINTS。
var BanHints = []string{
	"封禁", "冻结", "停用", "禁用", "违规", "拉黑", "黑名单",
	"投诉", "异常使用", "限制使用", "风控", "热点", "15分钟",
}

// rcMeanings 是 Portal reasoncode 的英文含义，登录失败时附加到提示里帮助排查。
var rcMeanings = map[int]string{
	1:  "Authentication rejected (invalid account or password)",
	27: "Incorrect password; please log in again",
	32: "No password is set for this account yet",
	40: "Please complete your personal information first",
	41: "Please bind a mobile phone number first",
	43: "The device MAC needs to be rebound",
	55: "Hotspot/tethering risk control triggered; wait before retrying",
}

// noRebindRC 是明确不属于设备 MAC 换绑场景的 reasoncode，出现时绝不触发 reBindMac。
// 注意 41 的文案含「绑定」二字（绑定手机号），必须显式排除。
var noRebindRC = map[int]bool{1: true, 27: true, 32: true, 40: true, 41: true, 55: true}

// ReasonCodeMeaning 返回 Portal reasoncode 的英文含义，未知时返回空串与 false。
func ReasonCodeMeaning(code int) (string, bool) {
	m, ok := rcMeanings[code]
	return m, ok
}

// LooksLikeBindHint 识别 Portal 返回的绑定/换绑/设备数超限类提示（用于自动换绑触发）。
// 封禁/停用类提示优先排除，避免把账号封禁误判为换绑场景。
func LooksLikeBindHint(text string) bool {
	t := strings.ToLower(text)
	for _, k := range BanHints {
		if strings.Contains(t, k) {
			return false
		}
	}
	for _, k := range BindHints {
		if strings.Contains(t, k) {
			return true
		}
	}
	return false
}

// hasHint 判断小写化后的文案是否包含任一提示词。
func hasHint(lowerText string, hints []string) bool {
	for _, k := range hints {
		if strings.Contains(lowerText, k) {
			return true
		}
	}
	return false
}

// AuthResponse 是 authLogin/reBindMac 响应的解析结果。
type AuthResponse struct {
	// OK 表示认证成功（data.resultCode==1 或顶层 status==1）。
	OK bool
	// RC 是结果码：data 为对象时取 data.resultCode，否则取顶层 status；
	// 缺失时为 0，是否真的存在看 HasRC。
	RC    int
	HasRC bool
	// Info 是 Portal 返回的提示文本（顶层 info 优先，其次 data.info）。
	Info string
	// Data 是顶层 data 为对象时的内容，否则为空 map。
	Data map[string]any
	// Raw 是原始响应字节。
	Raw []byte
	// ReasonCode 是 data.reasoncode 的数值，是否存在看 HasReasonCode。
	ReasonCode    int
	HasReasonCode bool
	// BindMAC 是 data.bindmac 的字符串形式（换绑时需要作为 userMac 回传）。
	BindMAC string
}

// asNumber 把 JSON 数值（float64/json.Number/int 等）与「纯数字字符串」统一转成
// float64，ok 表示转换成功。布尔值与空串不算数值。
func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// asInt 把 JSON 数值或数字字符串转成整数；非整数小数（如 43.9）与越界值返回 ok=false，
// 不做截断。整数形式的浮点（如 43.0）仍按数值 43 处理。
func asInt(v any) (int, bool) {
	f, ok := asNumber(v)
	if !ok {
		return 0, false
	}
	return integralFloatToInt(f)
}

// asStrictNumber 只接受 JSON 数值类型（float64/json.Number/int 等），
// 不接受字符串：用于与 Python 的 `status == 1`、`resultCode == 1` 判定严格对齐
// （Python 中字符串 "1" 与整数 1 不相等）。
func asStrictNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// asStrictInt 是 asStrictNumber 的整数版本；只接受精确的整数值，拒绝非整数小数与越界值。
func asStrictInt(v any) (int, bool) {
	f, ok := asStrictNumber(v)
	if !ok {
		return 0, false
	}
	return integralFloatToInt(f)
}

// integralFloatToInt 将精确整数值的 float64 转为 int；不做向零截断，避免 1.9 被误判为 1。
func integralFloatToInt(f float64) (int, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return 0, false
	}
	n, err := strconv.Atoi(strconv.FormatFloat(f, 'f', -1, 64))
	if err != nil {
		return 0, false
	}
	return n, true
}

// asText 把任意 JSON 值格式化成参考实现 str() 风格的文本，ok=false 表示值不存在。
func asText(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	case json.Number:
		return JSONNumberText(t), true
	case float64, bool:
		return JSONNumberText(t), true
	}
	return JSONNumberText(v), true
}

// JSONNumberText 把 JSON 值格式化成与参考实现 str() 一致的文本：
// 整数形式的数字不带小数点（1234.0 -> "1234"），bool 为 True/False，nil 为 None，
// 字符串原样返回，其余用 fmt.Sprint。
func JSONNumberText(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return strconv.FormatInt(i, 10)
		}
		if f, err := t.Float64(); err == nil {
			return formatFloat(f)
		}
		return t.String()
	case float64:
		return formatFloat(t)
	case float32:
		return formatFloat(float64(t))
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	}
	return fmt.Sprint(v)
}

// formatFloat 输出整数值浮点数不带小数点，其余用最短可回读表示。
func formatFloat(f float64) string {
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// decodeJSONObject 把原始响应按 UTF-8（无效字节替换）解码为 JSON 对象。
// 非 JSON、顶层非对象或解析失败时返回 ErrInvalidAuthResponse 包装的错误，
// 错误信息中包含响应前 200 字节，便于排查。
func decodeJSONObject(raw []byte) (map[string]any, error) {
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	var dec any
	if err := json.Unmarshal([]byte(text), &dec); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidAuthResponse, snippet(text))
	}
	obj, ok := dec.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrInvalidAuthResponse, snippet(text))
	}
	return obj, nil
}

// snippet 截取响应文本前 maxErrorSnippet 字节用于错误信息。
// 截断点回退到 UTF-8 字符边界，避免把多字节字符切成半个。
func snippet(text string) string {
	if len(text) <= maxErrorSnippet {
		return text
	}
	cut := maxErrorSnippet
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// ParseAuthResponse 解析 authLogin 响应：
//
//	{"data":{"resultCode":N,...},"info":"..."}  // 现代结构，成功以 data.resultCode==1 判定
//	{"status":N,"info":"..."}                    // 旧结构，成功以 status==1 判定
//
// data 为对象时 rc 取 data.resultCode、info 取顶层 info 或 data.info、ok 为
// rc==1 或顶层 status==1；data 不是对象时 rc 取顶层 status。reasoncode/bindmac
// 只从 data 中提取。非 JSON 或顶层非对象返回 ErrInvalidAuthResponse。
func ParseAuthResponse(raw []byte) (AuthResponse, error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return AuthResponse{Raw: raw}, err
	}
	r := AuthResponse{Raw: raw, Data: map[string]any{}}
	dataObj, hasDataObj := obj["data"].(map[string]any)
	if hasDataObj {
		r.Data = dataObj
	}
	// 与参考实现 rc = d.get("resultCode") if d else dec.get("status") 对齐：
	// data 不是对象或为空对象时，结果码回退到顶层 status。
	if hasDataObj && len(dataObj) > 0 {
		if v, ok := asStrictInt(dataObj["resultCode"]); ok {
			r.RC, r.HasRC = v, true
		}
	} else if v, ok := asStrictInt(obj["status"]); ok {
		r.RC, r.HasRC = v, true
	}
	if v, ok := asStrictInt(obj["status"]); ok && v == 1 {
		r.OK = true
	}
	if r.HasRC && r.RC == 1 {
		r.OK = true
	}
	if s, ok := asText(obj["info"]); ok && s != "" {
		r.Info = s
	} else if hasDataObj {
		if s, ok := asText(dataObj["info"]); ok {
			r.Info = s
		}
	}
	if hasDataObj {
		// reasoncode 额外接受「纯数字字符串」：部分 Portal 版本会返回 "43" 这类字符串，
		// 而换绑判定依赖它，这里做稳健处理（RC/status 仍与 Python 一样严格比较数值）。
		if v, ok := asInt(dataObj["reasoncode"]); ok {
			r.ReasonCode, r.HasReasonCode = v, true
		}
		if s, ok := asText(dataObj["bindmac"]); ok {
			r.BindMAC = s
		}
	}
	return r, nil
}

// NeedsRebind 判定是否需要调用 reBindMac 换绑：
//
//	(rc==2 且 reasoncode==43) 或 (info 像换绑提示且 reasoncode 不属于 {1,27,32,40,41,55})
//
// 封禁/停用类文案优先排除。缺少 bindmac 的情况由调用方给出专用文案。
func (r AuthResponse) NeedsRebind() bool {
	lowerInfo := strings.ToLower(r.Info)
	// 封禁/停用/风控类提示拥有最高优先级，reasoncode=43 也不能绕过。
	if hasHint(lowerInfo, BanHints) {
		return false
	}
	if r.HasReasonCode && r.RC == 2 && r.ReasonCode == 43 {
		return true
	}
	if !hasHint(lowerInfo, BindHints) {
		return false
	}
	if r.HasReasonCode && noRebindRC[r.ReasonCode] {
		return false
	}
	return true
}

// ShouldAutoRebind 表示在账号开启 auto_rebind 时是否应自动换绑。
func (r AuthResponse) ShouldAutoRebind(autoRebind bool) bool {
	return autoRebind && r.NeedsRebind()
}

// FailureMessage 生成登录失败提示，与参考实现一致：
// reasoncode 有已知含义时输出 "info (reasoncode=X: meaning)"（info 为空时用
// "Login failed: resultCode=X"），否则返回 info；info 也为空时返回
// "Login failed: resultCode=X"。换绑相关分支由调用方处理。
func (r AuthResponse) FailureMessage() string {
	if r.HasReasonCode {
		if meaning, ok := ReasonCodeMeaning(r.ReasonCode); ok {
			base := r.Info
			if base == "" {
				base = r.failureBase()
			}
			return fmt.Sprintf("%s (reasoncode=%d: %s)", base, r.ReasonCode, meaning)
		}
	}
	if r.Info != "" {
		return r.Info
	}
	return r.failureBase()
}

// failureBase 返回不带 reasoncode 含义的兜底文案，与参考实现
// "Login failed: resultCode=%s" % rc 对齐（rc 缺失时 Python 输出 None）。
func (r AuthResponse) failureBase() string {
	if r.HasRC {
		return fmt.Sprintf("Login failed: resultCode=%d", r.RC)
	}
	return "Login failed: resultCode=None"
}

// ParseQueryAuthState 解析 queryAuthState 响应：
//
//	online=false                    顶层 status 不是 1（或缺失）
//	online=true, onlineTime=nil     status==1 但没有可用的在线时长
//	online=true, onlineTime=&n      status==1 且 data.data.onlineTime 为 >=0 的数值（截断为秒）
//
// 非 JSON 或顶层非对象返回 ErrInvalidAuthResponse。
func ParseQueryAuthState(raw []byte) (online bool, onlineTime *int, err error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return false, nil, err
	}
	if v, ok := asStrictInt(obj["status"]); !ok || v != 1 {
		return false, nil, nil
	}
	if inner, ok := obj["data"].(map[string]any); ok {
		if state, ok := inner["data"].(map[string]any); ok {
			if f, ok := asNumber(state["onlineTime"]); ok && f >= 0 {
				n := int(f)
				return true, &n, nil
			}
		}
	}
	return true, nil, nil
}

// ParseLogoutResponse 解析 authLogout 响应：
//
//	ok=true                 顶层 status 为数值 1
//	ok=false, msg="..."      否则给出与参考实现一致的提示文本：info 非空时用它，
//	                         缺失时用 "status=" + Python 风格值（None/0/字符串）
//
// 非 JSON 或顶层非对象返回 ErrInvalidAuthResponse（调用方可自行加前缀）。
func ParseLogoutResponse(raw []byte) (ok bool, msg string, err error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return false, "", err
	}
	if v, has := asStrictInt(obj["status"]); has && v == 1 {
		return true, "", nil
	}
	if s, has := asText(obj["info"]); has && s != "" {
		return false, s, nil
	}
	return false, "status=" + JSONNumberText(obj["status"]), nil
}

// ParseRebindResponse 解析 reBindMac 响应：
//
//	ok = 顶层 status 为数值 1，或顶层 data 为数值 1（字符串 "1"、bool 均不算）
//
// info 为顶层 info 文本，data 为顶层 data 原值（缺失为 nil），便于调用方在失败
// 时输出 "reBindMac failed: data=<value>"。非 JSON 或顶层非对象返回
// ErrInvalidAuthResponse。
func ParseRebindResponse(raw []byte) (ok bool, info string, data any, err error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return false, "", nil, err
	}
	if v, has := asStrictInt(obj["status"]); has && v == 1 {
		ok = true
	}
	if v, has := asStrictNumber(obj["data"]); has && v == 1 {
		ok = true
	}
	if s, has := asText(obj["info"]); has {
		info = s
	}
	return ok, info, obj["data"], nil
}
