package daemon

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/version"
)

// usageText 是未知子命令时输出的用法说明。
const usageText = "用法: giwifi-portal {login [name]|logout [name]|status|log|check|sync-ua3f|check-config|run}"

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
			a.printf("[giwifi-portal] UA3F 同步失败: %s\n", err.Error())
			return 1
		}
		return 0
	case "check-config":
		return a.cmdCheckConfig(ctx)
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

// cmdLogin 登录指定账号或全部账号，并返回 0/1/2 退出码。
func (a *App) cmdLogin(ctx context.Context, name string) int {
	cfg := a.loadGlobal()
	baseURL := cfg.BaseURL
	allAccounts := a.loadAccounts()
	var targets []config.Account
	if name != "" {
		targets = config.ResolveAccounts(allAccounts, name, func(sid string) (string, bool) {
			return a.uciSectionUsername(ctx, sid)
		})
		if len(targets) == 0 {
			a.printf("错误: 账号 %s 不存在或未启用\n", name)
			return 3
		}
	} else if len(allAccounts) == 0 {
		a.printf("错误: 没有已启用且配置完整的账号\n")
		return 3
	} else {
		targets = allAccounts
	}
	overallOK := true
	daemonRuns := a.IsDaemonRunning()
	for _, acct := range targets {
		label := accountLabel(acct)
		ready, why := a.Net.IfaceReady(ctx, acct.Interface, baseURL)
		if !ready && strings.Contains(why, "没有默认网关") {
			a.Net.EnsureDefaultRoute(ctx, acct.Interface)
			ready, why = a.Net.IfaceReady(ctx, acct.Interface, baseURL)
		}
		if !ready {
			a.printf("[%s] 警告: %s\n", label, why)
			if containsAny(why, "ARP", "网关", "路由") {
				overallOK = false
				continue
			}
		}
		online, _, err := a.queryOnlineState(ctx, baseURL, acct, nil)
		if err != nil {
			a.printf("[%s] 在线状态检查异常: %s（继续尝试登录）\n", label, a.netErrorText(baseURL, acct, err))
			online = false
		}
		if online {
			if daemonRuns {
				if !a.enqueueRelogin(acct) {
					a.printf("[%s] 提交重登任务失败: 守护进程正在运行，但重登队列不可用\n", label)
					overallOK = false
					continue
				}
				a.printf("[%s] 当前已在线，已提交重登任务\n", label)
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
			if !a.enqueueRelogin(acct) {
				a.printf("[%s] 提交重登任务失败: 守护进程正在运行，但重登队列不可用\n", label)
				overallOK = false
				continue
			}
			a.printf("[%s] 当前离线，已提交重登任务\n", label)
			continue
		}
		ok, info := a.loginWithRetry(ctx, baseURL, acct, nil)
		a.recordLog(ok, info, "login", label)
		if ok {
			a.printf("[%s] 登录成功: %s\n", label, info)
			a.policyApply(ctx)
		} else {
			a.printf("[%s] 登录失败: %s\n", label, info)
			overallOK = false
			if strings.Contains(info, "403") || strings.Contains(info, "Forbidden") {
				a.printf("[%s] 提示: Portal 拒绝了当前 User-Agent。\n", label)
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
			a.printf("未找到账号: %s\n", name)
			return 1
		}
	} else {
		targets = allAccounts
	}
	rc := 0
	for _, acct := range targets {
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
		a.printf("无已启用账号\n")
		return 1
	}
	allOnline := true
	for _, acct := range accounts {
		label := accountLabel(acct)
		online, ot, err := a.queryOnlineState(ctx, baseURL, acct, nil)
		if err != nil {
			if a.probeConnectivity(ctx, baseURL, acct.Interface) {
				a.printf("[%s] 在线（Portal 会话查询受限，链路正常）\n", label)
				continue
			}
			a.printf("[%s] 状态查询异常: %s\n", label, err.Error())
			allOnline = false
			continue
		}
		if online {
			if ot != nil {
				a.printf("[%s] 在线，当前在线时长 %s\n", label, formatDuration(*ot))
			} else {
				a.printf("[%s] 在线\n", label)
			}
		} else {
			a.printf("[%s] 掉线\n", label)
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
	for _, acct := range accounts {
		label := accountLabel(acct)
		online, err := a.checkOnline(ctx, baseURL, acct, nil)
		if err != nil {
			a.printf("[%s] 检查异常: %s\n", label, err.Error())
			hasError = true
			continue
		}
		stateText := "掉线"
		if online {
			stateText = "在线"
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
		a.printf("暂无认证日志\n")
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
		a.printf("接口 %s 同时被账号 %s 与 %s 绑定\n", c.Interface, c.First, c.Second)
	}
	if len(conflicts) > 0 {
		return 1
	}
	return 0
}
