package daemon

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/netstate"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/version"
)

// usageText 是未知子命令时输出的用法说明。
const usageText = "Usage: giwifi-portal {login [name]|logout [name]|status|log|check|sync-ua3f|check-config|wifi <command>|run}"

// uciSectionPattern 限定传给 uci CLI 的段名只含字母、数字与下划，防注入。
var uciSectionPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Execute 是 CLI 子命令分派入口；返回与参考实现兼容的进程退出码。
func (a *App) Execute(ctx context.Context, args []string) int {
	cmd := "run"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "login":
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		return a.cmdLogin(ctx, name)
	case "logout":
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		return a.cmdLogoutCommand(ctx, name)
	case "check":
		return a.cmdCheck(ctx)
	case "log":
		return a.cmdLog(ctx)
	case "status":
		return a.cmdStatus(ctx)
	case "sync-ua3f":
		if err := a.syncUA3F(ctx); err != nil {
			a.printf("[giwifi-portal] UA3F sync failed: %s\n", err.Error())
			return 1
		}
		return 0
	case "check-config":
		return a.cmdCheckConfig(ctx)
	case "wifi":
		return a.cmdWiFi(ctx, args[1:])
	case "run":
		if err := a.Run(ctx); err != nil {
			a.printf("[giwifi-portal] %s\n", err.Error())
			return 1
		}
		return 0
	case "version", "--version", "-version", "-v":
		a.printf("giwifi-portal %s\n", version.Version)
		return 0
	default:
		a.println(usageText)
		return 2
	}
}

// uciSectionUsername 用 uci CLI 按段名反查 username，兼容 LuCI 匿名段的 cfgXXXXXX 内部名。
func (a *App) uciSectionUsername(ctx context.Context, sid string) (string, bool) {
	if !uciSectionPattern.MatchString(sid) {
		return "", false
	}
	conf := filepath.Base(a.UCIPath)
	out, err := a.runCommand(ctx, 5*time.Second, "uci", "get", conf+"."+sid+".username")
	if err != nil {
		return "", false
	}
	name := strings.TrimSpace(validUTF8(out))
	return name, name != ""
}

// cmdLogin 登录指定账号或全部账号，并返回 0/1/3 退出码。
func (a *App) cmdLogin(ctx context.Context, name string) int {
	allAccounts := a.loadAccounts()
	var targets []config.Account
	if name != "" {
		targets = config.ResolveAccounts(allAccounts, name, func(sid string) (string, bool) {
			return a.uciSectionUsername(ctx, sid)
		})
		if len(targets) == 0 {
			a.printf("Error: account %s does not exist or is not enabled\n", name)
			return 3
		}
	} else if len(allAccounts) == 0 {
		a.printf("Error: no enabled accounts with complete configuration\n")
		return 3
	} else {
		targets = allAccounts
	}
	return a.loginTargets(ctx, targets)
}

// loginTargets 对一组账号执行既有登录/强制重登逻辑；绑定 wifi_wan 的账号先动态解析出当前 l3_device。
// 动态解析失败时不登录、也不回退到系统默认路由；守护运行时只把原始账号（稳定队列键）提交给重登队列。
func (a *App) loginTargets(ctx context.Context, targets []config.Account) int {
	cfg := a.loadGlobal()
	baseURL := cfg.BaseURL
	overallOK := true
	daemonRuns := a.IsDaemonRunning()
	for _, raw := range targets {
		acct, reason, ok := a.resolveAccount(ctx, raw)
		label := accountLabel(raw)
		if ok {
			label = accountLabel(acct)
		}
		if !ok {
			a.printf("[%s] Warning: %s\n", label, reason)
			overallOK = false
			continue
		}
		ready, why := a.Net.IfaceReady(ctx, acct.Interface, baseURL)
		if !ready && netstate.IsMissingDefaultGateway(why) {
			a.Net.EnsureDefaultRoute(ctx, acct.Interface)
			ready, why = a.Net.IfaceReady(ctx, acct.Interface, baseURL)
		}
		if !ready {
			a.printf("[%s] Warning: %s\n", label, why)
			if acct.WifiWAN != "" || netstate.IsGatewayOrRouteFailure(why) {
				overallOK = false
				continue
			}
		}
		online, _, err := a.queryOnlineState(ctx, baseURL, acct, nil)
		if err != nil {
			a.printf("[%s] Online status check error: %s (continuing with login)\n", label, a.netErrorText(baseURL, acct, err))
			online = false
		}
		if online {
			if daemonRuns {
				if !a.enqueueRelogin(raw) {
					a.printf("[%s] Failed to submit relogin task: daemon is running but the relogin queue is unavailable\n", label)
					overallOK = false
					continue
				}
				a.printf("[%s] Already online; relogin task submitted\n", label)
			} else {
				ok, _ := a.forceRelogin(ctx, baseURL, acct, nil)
				if !ok {
					overallOK = false
				}
			}
			continue
		}
		if daemonRuns {
			// 离线账号同样交给账号专属监控协程处理，绝不在 CLI 进程与守护并发登录。
			if !a.enqueueRelogin(raw) {
				a.printf("[%s] Failed to submit relogin task: daemon is running but the relogin queue is unavailable\n", label)
				overallOK = false
				continue
			}
			a.printf("[%s] Currently offline; relogin task submitted\n", label)
			continue
		}
		ok, info, _ := a.loginWithRetry(ctx, baseURL, acct, nil)
		a.recordLog(ok, info, "login", label)
		if ok {
			a.printf("[%s] Login succeeded: %s\n", label, info)
			a.policyApply(ctx)
		} else {
			a.printf("[%s] Login failed: %s\n", label, info)
			overallOK = false
			if strings.Contains(info, "403") || strings.Contains(info, "Forbidden") {
				a.printf("[%s] Hint: Portal rejected the current User-Agent.\n", label)
			}
		}
	}
	if overallOK {
		return 0
	}
	return 1
}

// cmdLogoutCommand 按标识或全部账号逐个执行注销。
func (a *App) cmdLogoutCommand(ctx context.Context, name string) int {
	baseURL := a.loadGlobal().BaseURL
	allAccounts := a.loadAccounts()
	var targets []config.Account
	if name != "" {
		targets = config.ResolveAccounts(allAccounts, name, func(sid string) (string, bool) {
			return a.uciSectionUsername(ctx, sid)
		})
		if len(targets) == 0 {
			a.printf("Account not found: %s\n", name)
			return 1
		}
	} else {
		targets = allAccounts
	}
	rc := 0
	for _, raw := range targets {
		acct, reason, ok := a.resolveAccount(ctx, raw)
		if !ok {
			a.printf("[%s] Logout error: %s\n", accountLabel(raw), reason)
			a.recordLog(false, "Logout error: "+reason, "logout", accountLabel(raw))
			if rc < 2 {
				rc = 2
			}
			continue
		}
		r := a.cmdLogout(ctx, baseURL, acct)
		// 退出码优先级 2(异常) > 1(业务失败) > 0(成功)，不能被后续账号的较小码覆盖。
		if r > rc {
			rc = r
		}
	}
	return rc
}

// cmdStatus 输出各账号在线状态与在线时长。
func (a *App) cmdStatus(ctx context.Context) int {
	baseURL := a.loadGlobal().BaseURL
	accounts := a.loadAccounts()
	if len(accounts) == 0 {
		a.printf("No enabled accounts\n")
		return 1
	}
	allOnline := true
	for _, raw := range accounts {
		acct, reason, ok := a.resolveAccount(ctx, raw)
		label := accountLabel(raw)
		if ok {
			label = accountLabel(acct)
		}
		if !ok {
			a.printf("[%s] Status error: %s\n", label, reason)
			allOnline = false
			continue
		}
		online, ot, err := a.queryOnlineState(ctx, baseURL, acct, nil)
		if err != nil {
			if a.probeConnectivity(ctx, baseURL, acct.Interface) {
				a.printf("[%s] Online (Portal session query limited; link is healthy)\n", label)
				continue
			}
			a.printf("[%s] Status query error: %s\n", label, err.Error())
			allOnline = false
			continue
		}
		if online {
			if ot != nil {
				a.printf("[%s] Online, current online duration %s\n", label, formatDuration(*ot))
			} else {
				a.printf("[%s] Online\n", label)
			}
		} else {
			a.printf("[%s] Offline\n", label)
			allOnline = false
		}
	}
	if allOnline {
		return 0
	}
	return 1
}

// cmdCheck 执行在线检查，返回 0=全部在线、1=掉线、2=查询异常。
func (a *App) cmdCheck(ctx context.Context) int {
	baseURL := a.loadGlobal().BaseURL
	accounts := a.loadAccounts()
	if len(accounts) == 0 {
		return 1
	}
	allOnline := true
	hasError := false
	for _, raw := range accounts {
		acct, reason, ok := a.resolveAccount(ctx, raw)
		label := accountLabel(raw)
		if ok {
			label = accountLabel(acct)
		}
		if !ok {
			a.printf("[%s] Offline (%s)\n", label, reason)
			allOnline = false
			continue
		}
		online, err := a.checkOnline(ctx, baseURL, acct, nil)
		if err != nil {
			a.printf("[%s] Check error: %s\n", label, err.Error())
			hasError = true
			continue
		}
		stateText := "Offline"
		if online {
			stateText = "Online"
		} else {
			allOnline = false
		}
		a.printf("[%s] %s\n", label, stateText)
	}
	if hasError {
		return 2
	}
	if !allOnline {
		return 1
	}
	return 0
}

// cmdLog 输出最近的认证日志行。
func (a *App) cmdLog(ctx context.Context) int {
	_ = ctx
	lines, err := a.Logger.ReadRecent(logfile.Keep)
	if err != nil || len(lines) == 0 {
		a.printf("No authentication log entries\n")
		return 1
	}
	for _, line := range lines {
		a.println(line)
	}
	return 0
}

// cmdCheckConfig 检查多个账号是否重复绑定同一接口。
func (a *App) cmdCheckConfig(ctx context.Context) int {
	_ = ctx
	conflicts := config.CheckConfig(a.UCIPath)
	for _, c := range conflicts {
		a.printf("Interface %s is bound by both accounts %s and %s\n", c.Interface, c.First, c.Second)
	}
	wifiConflicts := config.CheckWiFiWANConfig(a.UCIPath)
	for _, c := range wifiConflicts {
		a.printf("WiFi uplink %s is bound by both accounts %s and %s\n", c.WiFiWAN, c.First, c.Second)
	}
	if len(conflicts) > 0 || len(wifiConflicts) > 0 {
		return 1
	}
	return 0
}
