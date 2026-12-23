package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/wifimanage"
)

// wifiUsageText 是 wifi 子命令的参数用法说明。
const wifiUsageText = "Usage: giwifi-portal wifi {scan [radio]|status|apply [name]|connect <name>|remove <name>}"

// WifiManager 抽象 WiFi 上联管理依赖；生产使用 *wifimanage.Manager，测试可注入桩。
type WifiManager interface {
	Scan(ctx context.Context, radio string) ([]wifimanage.ScanResult, error)
	Status(ctx context.Context) wifimanage.Report
	Apply(ctx context.Context, name, portalURL string) ([]wifimanage.ApplyResult, error)
	Remove(ctx context.Context, name string) error
	Resolve(ctx context.Context, wanName string) (string, string)
	Recover(ctx context.Context, wanName string) (bool, error)
}

// accountInterface 返回账号当前生效的 Linux 网卡名与不可用原因。
// 未绑定 wifi_wan 的账号返回静态 interface（空串表示沿用系统默认路由）；
// 绑定 wifi_wan 的账号按 netifd 当前 l3_device 动态解析，解析失败时 ok=false，
// 调用方绝不能把这种情况退化为默认路由认证。
func (a *App) accountInterface(ctx context.Context, acct config.Account) (iface, reason string, ok bool) {
	if acct.WifiWAN == "" {
		return acct.Interface, "", true
	}
	if a.Wifi == nil {
		return "", fmt.Sprintf("WiFi uplink %s cannot be resolved: WiFi manager is unavailable", acct.WifiWAN), false
	}
	dev, why := a.Wifi.Resolve(ctx, acct.WifiWAN)
	if dev == "" {
		if why == "" {
			why = fmt.Sprintf("WiFi uplink %s is not ready", acct.WifiWAN)
		}
		return "", why, false
	}
	return dev, "", true
}

// resolveAccount 返回填充了有效 Interface 的账号副本；ok=false 时 reason 说明未就绪原因。
func (a *App) resolveAccount(ctx context.Context, acct config.Account) (config.Account, string, bool) {
	dev, reason, ok := a.accountInterface(ctx, acct)
	if !ok {
		return acct, reason, false
	}
	acct.Interface = dev
	return acct, "", true
}

// printJSON 把结构化结果以 UTF-8 JSON 写入应用输出（不转义 HTML 字符，不包含密码）。
func (a *App) printJSON(v any) int {
	enc := json.NewEncoder(a.Out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		a.printf("Error: failed to encode JSON output: %s\n", err)
		return 1
	}
	return 0
}

// cmdWiFi 分派 wifi 子命令：扫描、状态、应用、连接并验证、移除生成配置。
func (a *App) cmdWiFi(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.println(wifiUsageText)
		return 2
	}
	if a.Wifi == nil {
		a.println("Error: WiFi manager is unavailable")
		return 1
	}
	switch args[0] {
	case "scan":
		if len(args) > 2 {
			a.println(wifiUsageText)
			return 2
		}
		radio := ""
		if len(args) == 2 {
			radio = args[1]
		}
		results, err := a.Wifi.Scan(ctx, radio)
		if err != nil {
			a.printf("WiFi scan failed: %s\n", err.Error())
			return 1
		}
		if results == nil {
			results = []wifimanage.ScanResult{}
		}
		return a.printJSON(results)
	case "status":
		if len(args) != 1 {
			a.println(wifiUsageText)
			return 2
		}
		return a.cmdWiFiStatus(ctx)
	case "apply":
		if len(args) > 2 {
			a.println(wifiUsageText)
			return 2
		}
		name := ""
		if len(args) == 2 {
			name = args[1]
		}
		return a.cmdWiFiApply(ctx, name)
	case "connect":
		if len(args) != 2 {
			a.println(wifiUsageText)
			return 2
		}
		return a.cmdWiFiConnect(ctx, args[1])
	case "remove":
		if len(args) != 2 {
			a.println(wifiUsageText)
			return 2
		}
		if err := a.Wifi.Remove(ctx, args[1]); err != nil {
			a.printf("WiFi remove failed: %s\n", err.Error())
			return 1
		}
		a.printf("WiFi uplink %s disconnected and its managed wireless/network configuration was removed\n", args[1])
		a.policyApply(ctx)
		return 0
	default:
		a.println(wifiUsageText)
		return 2
	}
}

// cmdWiFiApply 应用启用 wifi_wan 的 UCI 配置并等待 netifd 与 IfaceReady 就绪。
func (a *App) cmdWiFiApply(ctx context.Context, name string) int {
	baseURL := a.loadGlobal().BaseURL
	results, err := a.Wifi.Apply(ctx, name, baseURL)
	if err != nil {
		a.printf("WiFi apply failed: %s\n", err.Error())
		return 1
	}
	if len(results) == 0 {
		a.printf("No enabled WiFi uplinks; stale managed wireless/network sections were cleaned up\n")
	} else {
		for _, r := range results {
			a.printf("WiFi uplink %s connected: device=%s ipv4=%s gateway=%s\n", r.Name, r.Device, r.IPv4, r.Gateway)
		}
	}
	a.policyApply(ctx)
	return 0
}

// cmdWiFiConnect 应用指定 wifi_wan 后复用既有登录流程验证所有绑定到它的启用账号。
func (a *App) cmdWiFiConnect(ctx context.Context, name string) int {
	baseURL := a.loadGlobal().BaseURL
	results, err := a.Wifi.Apply(ctx, name, baseURL)
	if err != nil {
		a.printf("WiFi connect failed: %s\n", err.Error())
		return 1
	}
	if len(results) == 0 {
		a.printf("WiFi connect failed: no ready result for wifi_wan %s\n", name)
		return 1
	}
	r := results[0]
	a.printf("WiFi uplink %s connected: device=%s ipv4=%s gateway=%s\n", r.Name, r.Device, r.IPv4, r.Gateway)
	// 链路就绪即可参与 ECMP；Portal 登录结果可能仍需等待，不影响策略重建。
	a.policyApply(ctx)
	accounts := a.loadAccounts()
	bound := make([]config.Account, 0)
	for _, acct := range accounts {
		if acct.WifiWAN == name {
			bound = append(bound, acct)
		}
	}
	if len(bound) == 0 {
		a.printf("WiFi uplink %s is connected, but no enabled account is bound to it (set option wifi_wan in the account section)\n", name)
		return 1
	}
	return a.loginTargets(ctx, bound)
}

// waitResolvedAccount 在 WiFi 逻辑接口重启后轮询动态 l3_device，直到解析成功、超时或上下文取消。
// 返回空 reason 表示解析成功；该函数不修改原账号，只在副本中填入当前 Interface。
func (a *App) waitResolvedAccount(ctx context.Context, acct config.Account) (config.Account, string) {
	deadline := a.Now().Add(30 * time.Second)
	lastReason := ""
	for {
		if err := ctx.Err(); err != nil {
			return acct, err.Error()
		}
		resolved, reason, ok := a.resolveAccount(ctx, acct)
		if ok {
			return resolved, ""
		}
		lastReason = reason
		if !a.Now().Before(deadline) {
			return acct, lastReason
		}
		if err := a.Sleep(ctx, time.Second); err != nil {
			return acct, err.Error()
		}
	}
}

// recoverWifiRelogin 在 WiFi 账号强制重登失败且属于可恢复故障时，通过 WifiManager 重启其逻辑接口，
// 重新解析当前 l3_device 并等待就绪后仅重试一次认证；绝不退化为默认路由认证。
func (a *App) recoverWifiRelogin(ctx context.Context, baseURL string, acct config.Account, sess *portal.Session) (bool, string) {
	label := accountLabel(acct)
	a.printf("[%s] Relogin failed; restarting WiFi uplink %s and retrying\n", label, acct.WifiWAN)
	if a.Wifi == nil {
		a.printf("[%s] WiFi manager is unavailable; cannot recover uplink %s\n", label, acct.WifiWAN)
		return false, "WiFi uplink recovery failed: WiFi manager is unavailable"
	}
	executed, recoverErr := a.Wifi.Recover(ctx, acct.WifiWAN)
	if recoverErr != nil {
		a.printf("[%s] WiFi uplink %s recovery failed: %s\n", label, acct.WifiWAN, recoverErr.Error())
		return false, "WiFi uplink recovery failed: " + recoverErr.Error()
	}
	if !executed {
		a.printf("[%s] WiFi uplink %s is being recovered by another operation; waiting for recovery to finish\n", label, acct.WifiWAN)
	}
	resolved, reason := a.waitResolvedAccount(ctx, acct)
	if reason != "" {
		a.printf("[%s] WiFi uplink %s recovery failed: %s\n", label, acct.WifiWAN, reason)
		return false, "WiFi uplink recovery failed: " + reason
	}
	ready, why := a.Net.WaitIfaceReady(ctx, resolved.Interface, baseURL, 30*time.Second)
	if !ready {
		return false, "Interface recovery failed: " + why
	}
	ok, info, _ := a.reloginOnce(ctx, baseURL, resolved, sess)
	return ok, info
}

// applyWifiAtStartup 在守护启动时同步 wifi_wan 配置：
// 有启用项时把最新配置写入插件自有 wireless/network 段并拉起 STA；
// 全部禁用时清理这些上联可能遗留的插件段（Remove 幂等，无残留不调用外部命令）；
// 未配置任何 wifi_wan 时直接跳过。失败只记录日志，不阻塞其它账号继续启动。
func (a *App) applyWifiAtStartup(ctx context.Context, baseURL string) {
	wans, warnings := config.LoadWifiWANsReport(a.UCIPath)
	for _, w := range warnings {
		a.println(w)
	}
	if len(wans) == 0 {
		return
	}
	hasEnabled := false
	for _, w := range wans {
		if w.Enabled {
			hasEnabled = true
			break
		}
	}
	if a.Wifi == nil {
		if hasEnabled {
			a.printf("[giwifi-portal] WiFi manager is unavailable; skipping WiFi uplink configuration\n")
		}
		return
	}
	if !hasEnabled {
		for _, w := range wans {
			if err := a.Wifi.Remove(ctx, w.Name); err != nil {
				a.printf("[giwifi-portal] Failed to clean up disabled WiFi uplink %s: %s\n", w.Name, err.Error())
			}
		}
		a.printf("[giwifi-portal] No enabled WiFi uplinks; cleaned up stale managed configuration\n")
		return
	}
	a.printf("[giwifi-portal] Applying configured WiFi uplinks\n")
	results, err := a.Wifi.Apply(ctx, "", baseURL)
	if err != nil {
		a.printf("[giwifi-portal] WiFi uplink configuration failed: %s\n", err.Error())
		return
	}
	for _, r := range results {
		a.printf("[giwifi-portal] WiFi uplink %s ready: device=%s ipv4=%s gateway=%s\n", r.Name, r.Device, r.IPv4, r.Gateway)
	}
	a.policyApply(ctx)
}

// cmdWiFiStatus 输出 radios 与 uplinks 状态 JSON，并为绑定账号补充 Portal 在线状态（失败时保持 null）。
func (a *App) cmdWiFiStatus(ctx context.Context) int {
	report := a.Wifi.Status(ctx)
	accounts, warnings := config.LoadAccountsReport(a.UCIPath)
	report.Warnings = append(report.Warnings, warnings...)
	byWAN := make(map[string][]config.Account)
	for _, acct := range accounts {
		if acct.WifiWAN != "" {
			byWAN[acct.WifiWAN] = append(byWAN[acct.WifiWAN], acct)
		}
	}
	baseURL := a.loadGlobal().BaseURL
	for i := range report.Uplinks {
		up := &report.Uplinks[i]
		bound := byWAN[up.Name]
		if len(bound) == 0 {
			continue
		}
		if up.Account == "" {
			up.Account = bound[0].Name
		}
		if up.State != "ready" || up.Device == "" {
			continue
		}
		acct := bound[0]
		acct.Interface = up.Device
		qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		online, _, err := a.queryOnlineState(qctx, baseURL, acct, nil)
		cancel()
		if err == nil {
			value := online
			up.AccountOnline = &value
		}
	}
	return a.printJSON(report)
}
