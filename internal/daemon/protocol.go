package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
)

// loginFailureNetwork 是网络类登录失败展示给用户与日志的文案，也用于自动轮询的普通退避输入；
// 是否触发重登接口恢复由内部独立的 recoverable 标志决定，不能依赖本字符串比较。
const loginFailureNetwork = "network error"

// reloginFailureIfaceUnavailable 是绑定接口尚未就绪时展示给用户的文案；
// 对应恢复资格同样由内部独立的 recoverable 标志表达，避免与 Portal 原始 info 发生文案碰撞。
const reloginFailureIfaceUnavailable = "interface unavailable"

// protocolFailureError 标记 Portal 业务协议类失败（HTTP 状态码、非 JSON、
// 表单/响应解析、本地加密参数等），与传输层网络故障区分开。
// 强制重登只在真正的网络/发送失败时恢复 WAN，不能因 Portal 5xx、403 或页面改版而闪断健康接口。
type protocolFailureError struct{ err error }

// Error 实现 error 接口。
func (e *protocolFailureError) Error() string { return e.err.Error() }

// Unwrap 保留底层错误，便于 errors.Is/As 判定。
func (e *protocolFailureError) Unwrap() error { return e.err }

// protocolFailure 把一次业务/协议错误包装为不可触发接口恢复的失败类别。
func protocolFailure(err error) error {
	if err == nil {
		return nil
	}
	var existing *protocolFailureError
	if errors.As(err, &existing) {
		return err
	}
	return &protocolFailureError{err: err}
}

// isRecoverableLoginError 判断登录错误是否来自可能随 WAN 复位恢复的网络故障。
// HTTP 业务错误、TLS/URL/响应体限制、协议解析错误与调用方取消均不触发 WAN 重启。
func isRecoverableLoginError(err error) bool {
	if err == nil {
		return false
	}
	var protocolErr *protocolFailureError
	if errors.As(err, &protocolErr) {
		return false
	}
	switch transport.KindOf(err) {
	case transport.KindInvalidURL, transport.KindTLS, transport.KindBodyTooLarge, transport.KindCanceled:
		return false
	case transport.KindTimeout, transport.KindNetwork, transport.KindHostUnreach, transport.KindBind:
		return true
	}
	// 裸 context 错误（非 transport 包装）仍视为调用方取消/截止，不属于网络恢复。
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// 测试桩或非 *transport.Error 的传输实现返回的普通错误按网络故障处理，
	// 以保留“网络异常时恢复接口并重试一次”的既有行为。
	return true
}

// phpsessidPattern 从登录页响应头/Cookie 中提取 PHPSESSID 会话值。
var phpsessidPattern = regexp.MustCompile(`(?i)PHPSESSID=([^;,\s]+)`)

// joinRef 复刻参考实现的 urljoin：绝对引用直接替换基地址路径/查询，相对引用拼接。
func joinRef(baseURL, ref string) string {
	base, err := url.Parse(baseURL)
	if err != nil {
		return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(ref, "/")
	}
	parsed, err := url.Parse(ref)
	if err != nil {
		return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(ref, "/")
	}
	return base.ResolveReference(parsed).String()
}

// baseHostPort 从 Portal 基地址解析主机名与端口，缺省按协议取 80/443。
func baseHostPort(baseURL string) (string, int) {
	pu, err := url.Parse(baseURL)
	if err != nil || pu == nil {
		return baseURL, 80
	}
	host := pu.Hostname()
	if host == "" {
		host = baseURL
	}
	port := 0
	if p := pu.Port(); p != "" {
		if v, err := strconv.Atoi(p); err == nil {
			port = v
		}
	}
	if port == 0 {
		if pu.Scheme == "https" || strings.HasPrefix(strings.ToLower(baseURL), "https://") {
			port = 443
		} else {
			port = 80
		}
	}
	return host, port
}

// loginHeaders 构造登录/认证请求的公共请求头，并在有会话时附带 Cookie。
func loginHeaders(loginURL, sid, ua string) map[string]string {
	hdrs := map[string]string{
		"Accept":           "application/json, text/javascript, */*; q=0.01",
		"Content-Type":     "application/x-www-form-urlencoded; charset=UTF-8",
		"Referer":          loginURL,
		"User-Agent":       ua,
		"X-Requested-With": "XMLHttpRequest",
	}
	if sid != "" {
		hdrs["Cookie"] = "PHPSESSID=" + sid
	}
	return hdrs
}

// validUTF8 把字节切片转换为合法 UTF-8 字符串，非法字节替换为 U+FFFD。
func validUTF8(b []byte) string {
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// truncateRunes 按 rune 安全截断字符串至最多 max 个字符，用于日志/报错。
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

// fetchLoginPage 获取登录页与 PHPSESSID；遇到 403 时按参考实现回退 Windows UA。
func (a *App) fetchLoginPage(ctx context.Context, baseURL, ua, iface string) (string, string, error) {
	pageURL := joinRef(baseURL, portal.LoginPath)
	fallback := portal.UAPresets["windows"]
	attempts := []string{ua}
	if ua != fallback {
		attempts = append(attempts, fallback)
	}
	for _, curUA := range attempts {
		resp, err := a.Client.Do(ctx, transport.Request{
			Method:    "GET",
			URL:       pageURL,
			Headers:   map[string]string{"User-Agent": curUA},
			Timeout:   10 * time.Second,
			Interface: iface,
		})
		if err != nil {
			return "", "", err
		}
		if resp.StatusCode == 403 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", "", protocolFailure(fmt.Errorf("failed to fetch login page: HTTP %d", resp.StatusCode))
		}
		sid := ""
		cookie := resp.GetHeader("set-cookie")
		if m := phpsessidPattern.FindStringSubmatch(cookie); len(m) >= 2 {
			sid = m[1]
		}
		return sid, validUTF8(resp.Body), nil
	}
	return "", "", protocolFailure(fmt.Errorf("failed to fetch login page: HTTP 403 (the selected User-Agent was rejected by Portal)"))
}

// ensureFresh 在会话过期时重新获取登录页并刷新 sign、userIp 与 PHPSESSID 缓存。
func (a *App) ensureFresh(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (string, string, error) {
	now := a.Now()
	if !sess.NeedsRefresh(now) {
		return sess.Sign, sess.UserIP, nil
	}
	sid, page, err := a.fetchLoginPage(ctx, baseURL, accountUA(acct), acct.Interface)
	if err != nil {
		return "", "", err
	}
	fields := portal.ParseLoginFields(page)
	sign := fields["sign"]
	userIP := fields["userIp"]
	sess.Update(sid, sign, userIP, now)
	return sess.Sign, sess.UserIP, nil
}

// postAuthRaw 序列化并加密表单后 POST 到 authLogin/reBindMac，返回已通过 JSON 语法检查的原始响应。
func (a *App) postAuthRaw(ctx context.Context, baseURL string, acct config.Account, loginURL, targetURL string, sid string, inputs []portal.Input, textCred, pwdCred, localMAC, iv, userMAC string) ([]byte, error) {
	_ = baseURL
	data, err := portal.EncryptForm(inputs, textCred, pwdCred, acct.Username, acct.Password, localMAC, userMAC, iv)
	if err != nil {
		return nil, protocolFailure(err)
	}
	action := targetURL + "?round=" + strconv.Itoa(a.RandIntn(1000))
	body := portal.EncodeAuthBody(data, iv)
	resp, err := a.Client.Do(ctx, transport.Request{
		Method:    "POST",
		URL:       action,
		Headers:   loginHeaders(loginURL, sid, accountUA(acct)),
		Body:      []byte(body),
		Timeout:   10 * time.Second,
		Interface: acct.Interface,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, protocolFailure(fmt.Errorf("login request failed: HTTP %d", resp.StatusCode))
	}
	raw := []byte(validUTF8(resp.Body))
	var probe any
	if err := jsonUnmarshal(raw, &probe); err != nil {
		return nil, protocolFailure(fmt.Errorf("login returned non-JSON: %s", truncateRunes(string(raw), 200)))
	}
	return raw, nil
}

// 包装 encoding/json，集中处理字节切片到 any 的转换。
func jsonUnmarshal(raw []byte, v *any) error {
	return json.Unmarshal(raw, v)
}

// rcText 把认证响应中的 resultCode 文本化，缺失返回 "None"。
func rcText(r portal.AuthResponse) string {
	if !r.HasRC {
		return "None"
	}
	return strconv.Itoa(r.RC)
}

// reasonCodeText 把 reasonCode 文本化，缺失返回 "None"。
func reasonCodeText(r portal.AuthResponse) string {
	if !r.HasReasonCode {
		return "None"
	}
	return strconv.Itoa(r.ReasonCode)
}

// failureFallback 生成失败信息：优先使用认证响应中的 info，否则报告 resultCode。
func failureFallback(r portal.AuthResponse) string {
	if r.Info != "" {
		return r.Info
	}
	return "Login failed: resultCode=" + rcText(r)
}

// doLogin 执行一次完整登录（含 403 回退、自动换绑和换绑后重新认证）。
// 网络/协议错误作为 error 返回，由调用方决定退避与日志；业务失败返回 (false, info, nil)。
func (a *App) doLogin(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string, error) {
	sid, pageHTML, err := a.fetchLoginPage(ctx, baseURL, accountUA(acct), acct.Interface)
	if err != nil {
		return false, "", err
	}
	if sess != nil {
		sess.SID = sid
	}
	loginURL := joinRef(baseURL, portal.LoginPath)
	authURL := joinRef(baseURL, "/gportal/web/authLogin")
	rebindURL := joinRef(baseURL, "/gportal/web/reBindMac")
	inputs, textCred, pwdCred, iv, err := portal.ParseLoginForm(pageHTML)
	if err != nil {
		return false, "", protocolFailure(err)
	}
	localMAC := a.accountMAC(acct)

	raw, err := a.postAuthRaw(ctx, baseURL, acct, loginURL, authURL, sid, inputs, textCred, pwdCred, localMAC, iv, "")
	if err != nil {
		return false, "", err
	}
	resp, err := portal.ParseAuthResponse(raw)
	if err != nil {
		return false, "", protocolFailure(err)
	}
	if resp.OK {
		info := resp.Info
		if info == "" {
			info = "Login succeeded"
		}
		return true, info, nil
	}

	a.printf("[giwifi-portal] authLogin raw response: %s\n", truncateRunes(string(raw), 500))

	if acct.AutoRebind && resp.NeedsRebind() {
		bindmac := resp.BindMAC
		if bindmac == "" {
			return false, fmt.Sprintf("Rebind failed: Portal did not return bindmac (original failure: %s)", failureFallback(resp)), nil
		}
		a.printf("[giwifi-portal] Bind/rebind hint detected (resultCode=%s reasoncode=%s bindmac=%s); calling reBindMac to rebind\n", rcText(resp), reasonCodeText(resp), bindmac)
		rbRaw, err := a.postAuthRaw(ctx, baseURL, acct, loginURL, rebindURL, sid, inputs, textCred, pwdCred, localMAC, iv, bindmac)
		if err != nil {
			return false, "", err
		}
		rbOK, rbInfo, rbData, err := portal.ParseRebindResponse(rbRaw)
		if err != nil {
			return false, "", protocolFailure(err)
		}
		if rbOK {
			a.printf("[giwifi-portal] reBindMac succeeded; waiting 6 seconds before re-authentication\n")
			if err := a.Sleep(ctx, 6*time.Second); err != nil {
				return false, "", err
			}
			raw2, err := a.postAuthRaw(ctx, baseURL, acct, loginURL, authURL, sid, inputs, textCred, pwdCred, localMAC, iv, "")
			if err != nil {
				return false, "", err
			}
			resp2, err := portal.ParseAuthResponse(raw2)
			if err != nil {
				return false, "", protocolFailure(err)
			}
			if resp2.OK {
				info2 := resp2.Info
				if info2 == "" {
					info2 = "Login succeeded"
				}
				return true, info2 + " (rebound and re-authenticated)", nil
			}
			info2 := resp2.Info
			if info2 == "" {
				info2 = "resultCode=" + rcText(resp2)
			}
			return false, fmt.Sprintf("Rebind succeeded but re-authentication failed: %s", info2), nil
		}
		if rbInfo == "" {
			rbInfo = fmt.Sprintf("reBindMac failed: data=%s", portal.JSONNumberText(rbData))
		}
		return false, fmt.Sprintf("reBindMac rebind failed: %s (original failure: %s)", rbInfo, failureFallback(resp)), nil
	}
	return false, resp.FailureMessage(), nil
}

// probeConnectivity 依次探测 Portal 主机与公共 DNS 的 TCP 可达性；任一可达即视为链路通。
func (a *App) probeConnectivity(ctx context.Context, baseURL, iface string) bool {
	host, port := baseHostPort(baseURL)
	// net.JoinHostPort 为 IPv6 字面量补方括号，避免拼成非法的 host:port。
	targets := []string{net.JoinHostPort(host, strconv.Itoa(port)), "223.5.5.5:80"}
	for _, target := range targets {
		if err := a.Client.ProbeTCP(ctx, target, iface, 4*time.Second); err == nil {
			return true
		}
	}
	return false
}

// queryOnlineState 返回 (online, onlineTime, error)。链路探测失败按参考实现视为掉线且不报错。
func (a *App) queryOnlineState(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, *int, error) {
	if !a.probeConnectivity(ctx, baseURL, acct.Interface) {
		return false, nil, nil
	}
	sid := ""
	sign := ""
	userIP := ""
	if sess != nil {
		var err error
		sign, userIP, err = a.ensureFresh(ctx, baseURL, acct, sess)
		if err != nil {
			return false, nil, err
		}
		sid = sess.SID
	} else {
		var pageHTML string
		var err error
		sid, pageHTML, err = a.fetchLoginPage(ctx, baseURL, accountUA(acct), acct.Interface)
		if err != nil {
			return false, nil, err
		}
		fields := portal.ParseLoginFields(pageHTML)
		sign = fields["sign"]
		userIP = fields["userIp"]
	}
	loginURL := joinRef(baseURL, portal.LoginPath)
	qasURL := joinRef(baseURL, "/gportal/web/queryAuthState")
	body := portal.EncodeFormFields([]portal.Field{{Name: "userIp", Value: userIP}, {Name: "sign", Value: sign}})
	resp, err := a.Client.Do(ctx, transport.Request{
		Method:    "POST",
		URL:       qasURL,
		Headers:   loginHeaders(loginURL, sid, accountUA(acct)),
		Body:      []byte(body),
		Timeout:   10 * time.Second,
		Interface: acct.Interface,
	})
	if err != nil {
		return false, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, nil, fmt.Errorf("queryAuthState HTTP %d", resp.StatusCode)
	}
	raw := []byte(validUTF8(resp.Body))
	online, onlineTime, err := portal.ParseQueryAuthState(raw)
	if err != nil {
		return false, nil, fmt.Errorf("queryAuthState response is not JSON")
	}
	return online, onlineTime, nil
}

// checkOnline 查询账号是否在线，返回在线布尔与查询错误。
func (a *App) checkOnline(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, error) {
	online, _, err := a.queryOnlineState(ctx, baseURL, acct, sess)
	return online, err
}

// formatDuration 把秒数格式化为 HH:MM:SS 文本。
func formatDuration(seconds int) string {
	if seconds < 0 {
		seconds = 0
	}
	h := seconds / 3600
	rem := seconds % 3600
	m := rem / 60
	s := rem % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

// netErrorText 将网络错误转换为面向用户的提示，主机不可达时附带接口排查建议。
func (a *App) netErrorText(baseURL string, acct config.Account, err error) string {
	if err == nil {
		return ""
	}
	var te *transport.Error
	if errors.As(err, &te) && te.Kind == transport.KindHostUnreach {
		host, _ := baseHostPort(baseURL)
		iface := acct.Interface
		if iface == "" {
			iface = "default route"
		}
		return fmt.Sprintf("Unable to reach Portal %s (interface=%s; check that WAN has a default gateway/route)", host, iface)
	}
	return err.Error()
}

// cmdLogout 注销指定账号。返回 0=已下线, 1=注销失败, 2=异常。
func (a *App) cmdLogout(ctx context.Context, baseURL string, acct config.Account) int {
	label := accountLabel(acct)
	rc, err := a.logoutAttempt(ctx, baseURL, acct)
	if err != nil {
		a.printf("[%s] Logout error: %s\n", label, err.Error())
		a.recordLog(false, "Logout error: "+err.Error(), "logout", label)
		return 2
	}
	return rc
}

// logoutAttempt 获取隐藏字段并向 authLogout 提交表单，返回 0=下线、1=业务失败、2=异常。
func (a *App) logoutAttempt(ctx context.Context, baseURL string, acct config.Account) (int, error) {
	label := accountLabel(acct)
	sid, pageHTML, err := a.fetchLoginPage(ctx, baseURL, accountUA(acct), acct.Interface)
	if err != nil {
		return 2, err
	}
	fields := portal.ParseLoginFields(pageHTML)
	logoutURL := joinRef(baseURL, "/gportal/web/authLogout")
	loginURL := joinRef(baseURL, portal.LoginPath)
	keys := []string{"nasName", "nasIp", "userIp", "userMac", "ssid", "apMac", "pid", "vlan", "sign", "iv", "redirectUrl", "portalTemplateId"}
	pairs := make([]portal.Field, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, portal.Field{Name: k, Value: fields[k]})
	}
	body := portal.EncodeFormFields(pairs)
	resp, err := a.Client.Do(ctx, transport.Request{
		Method:    "POST",
		URL:       logoutURL,
		Headers:   loginHeaders(loginURL, sid, accountUA(acct)),
		Body:      []byte(body),
		Timeout:   10 * time.Second,
		Interface: acct.Interface,
	})
	if err != nil {
		return 2, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 2, fmt.Errorf("logout request failed: HTTP %d", resp.StatusCode)
	}
	raw := []byte(validUTF8(resp.Body))
	ok, msg, perr := portal.ParseLogoutResponse(raw)
	if perr != nil {
		return 2, fmt.Errorf("logout returned non-JSON: %s", truncateRunes(string(raw), 200))
	}
	if ok {
		a.printf("[%s] Logged out\n", label)
		a.recordLog(true, "Logged out", "logout", label)
		return 0, nil
	}
	a.printf("[%s] Logout failed: %s\n", label, msg)
	a.recordLog(false, "Logout failed: "+msg, "logout", label)
	return 1, nil
}

// tryLogin 执行一次登录尝试。第三个返回值仅在传输层可恢复网络故障且调用方上下文仍有效时为 true；
// HTTP/协议等非网络失败以及调用方取消都保留真实原因作为 info，不用展示文案充当内部哨兵。
func (a *App) tryLogin(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string, bool) {
	ok, info, err := a.doLogin(ctx, baseURL, acct, sess)
	if err != nil {
		reason := a.netErrorText(baseURL, acct, err)
		a.printf("[%s] Login error: %s\n", accountLabel(acct), reason)
		// 仅当调用方上下文仍有效时才把传输错误视为可通过恢复 WAN 重试的故障；
		// 服务停止/调用方 deadline 到期时不得触发接口恢复。
		if ctx.Err() == nil && isRecoverableLoginError(err) {
			return false, loginFailureNetwork, true
		}
		return false, reason, false
	}
	return ok, info, false
}

// loginWithRetry 在 Portal 限流提示时等待 6 秒重试一次。
// 限流提示来自 Portal 返回的原始 info（中文），匹配词保持原样，不随日志文案翻译。
func (a *App) loginWithRetry(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string, bool) {
	ok, info, recoverable := a.tryLogin(ctx, baseURL, acct, sess)
	if ok {
		return true, info, false
	}
	if strings.Contains(info, "频繁") || strings.Contains(info, "5秒后再试") {
		a.printf("[%s] Too many attempts; waiting 6 seconds before retrying authentication\n", accountLabel(acct))
		if err := a.Sleep(ctx, 6*time.Second); err != nil {
			return false, err.Error(), false
		}
		return a.tryLogin(ctx, baseURL, acct, sess)
	}
	return false, info, recoverable
}

// reloginOnce 在接口就绪后检查在线状态，必要时先注销再重登。
// 第三个返回值表示失败是否属于可触发接口恢复的类别（接口未就绪或仍有效上下文下的网络错误），
// 与展示给用户的 info 文本解耦；取消、业务或协议失败绝不因文案碰巧相同而触发恢复。
func (a *App) reloginOnce(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string, bool) {
	label := accountLabel(acct)
	if err := ctx.Err(); err != nil {
		return false, err.Error(), false
	}
	ready, why := a.Net.IfaceReady(ctx, acct.Interface, baseURL)
	if !ready {
		a.printf("[%s] Relogin skipped: %s\n", label, why)
		if err := ctx.Err(); err != nil {
			return false, err.Error(), false
		}
		return false, reloginFailureIfaceUnavailable, true
	}
	online := false
	var err error
	if sess != nil {
		online, _, err = a.queryOnlineState(ctx, baseURL, acct, sess)
	} else {
		online, _, err = a.queryOnlineState(ctx, baseURL, acct, &portal.Session{MaxAge: portal.DefaultSessionMaxAge})
	}
	if err != nil {
		a.printf("[%s] Pre-relogin check error: %s\n", label, err.Error())
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr.Error(), false
		}
		online = false
	}
	if online {
		a.printf("[%s] Currently online; starting relogin\n", label)
		a.cmdLogout(ctx, baseURL, acct)
		if err := a.Sleep(ctx, 3*time.Second); err != nil {
			return false, err.Error(), false
		}
	} else {
		a.printf("[%s] Currently offline; logging in directly\n", label)
	}
	return a.loginWithRetry(ctx, baseURL, acct, sess)
}

// forceRelogin 强制注销后登录；仅在上下文仍有效且遇到可恢复网络错误或接口未就绪时重启接口并重试一次。
func (a *App) forceRelogin(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string) {
	label := accountLabel(acct)
	ok, info, recoverable := a.reloginOnce(ctx, baseURL, acct, sess)
	if !ok && recoverable {
		if ctxErr := ctx.Err(); ctxErr != nil {
			info = ctxErr.Error()
		} else if acct.WifiWAN != "" {
			ok, info = a.recoverWifiRelogin(ctx, baseURL, acct, sess)
		} else {
			a.printf("[%s] Relogin failed (%s); restarting interface %s and retrying\n", label, info, acct.Interface)
			if executed, recoverErr := a.Net.RecoverInterface(ctx, acct.Interface); recoverErr != nil {
				a.printf("[%s] Interface %s recovery failed: %s\n", label, acct.Interface, recoverErr.Error())
			} else if !executed {
				a.printf("[%s] Interface %s is being recovered by another account; waiting for recovery to finish\n", label, acct.Interface)
			}
			ready, why := a.Net.WaitIfaceReady(ctx, acct.Interface, baseURL, 30*time.Second)
			if ready {
				ok, info, _ = a.reloginOnce(ctx, baseURL, acct, sess)
			} else {
				info = "Interface recovery failed: " + why
			}
		}
	}
	a.recordLog(ok, info, "relogin", label)
	if ok {
		a.policyApply(ctx)
	}
	result := "Relogin failed"
	if ok {
		result = "Relogin succeeded"
	}
	a.printf("[%s] %s: %s\n", label, result, info)
	return ok, info
}

// syncUA3F 保存配置时把全局 ua3f_sync_ua 同步给 UA3F（幂等、未安装或空值跳过）。
// uci get 失败视为 UA3F 未安装/未配置而跳过；任一写入、提交或重启失败都返回 error。
func (a *App) syncUA3F(ctx context.Context) error {
	cfg := a.loadGlobal()
	raw := cfg.UA3FSyncUA
	if raw == "" {
		return nil
	}
	ua := raw
	_, isPreset := portal.UAPresets[raw]
	if isPreset {
		ua = portal.UAPresets[raw]
	}
	out, err := a.runCommand(ctx, 5*time.Second, "uci", "get", "ua3f.main.ua")
	if err != nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cur := strings.TrimSpace(validUTF8(out))
	if cur == "" || cur == ua {
		return nil
	}
	if _, err := a.runCommand(ctx, 5*time.Second, "uci", "set", "ua3f.main.ua="+ua); err != nil {
		return fmt.Errorf("failed to write UA3F configuration: %w", err)
	}
	if _, err := a.runCommand(ctx, 5*time.Second, "uci", "commit", "ua3f"); err != nil {
		return fmt.Errorf("failed to commit UA3F configuration: %w", err)
	}
	if _, err := a.runCommand(ctx, 15*time.Second, "/etc/init.d/ua3f", "restart"); err != nil {
		return fmt.Errorf("failed to restart UA3F: %w", err)
	}
	if isPreset {
		a.printf("UA3F sync: UA updated to device type %s\n", raw)
	} else {
		a.printf("UA3F sync: UA updated\n")
	}
	return nil
}
