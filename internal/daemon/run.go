package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
)

// waitForTrigger 最多等待 timeout；若期间收到手动/定时重登信号或 context 取消则提前返回。
// 与参考实现一致：等待函数不消费/清除触发信号，由账号循环顶部负责消费，避免丢触发。
func waitForTrigger(ctx context.Context, trigger <-chan struct{}, timeout time.Duration) (hit bool, stopped bool) {
	if timeout < time.Second {
		timeout = time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, true
	case <-trigger:
		return true, false
	case <-timer.C:
		return false, false
	}
}

// runAccount 是单账号监控循环：定期检查、掉线重登、定时重启接口并响应强制重登触发。
func (a *App) runAccount(ctx context.Context, cancel context.CancelFunc, acct config.Account, trigger <-chan struct{}) {
	label := accountLabel(acct)
	startCfg := a.loadGlobal()
	a.printf("[giwifi-portal] 启动账号监控: %s 间隔=%ds 账号=%s\n", label, startCfg.Interval, logfile.MaskAccount(acct.Username))
	sess := &portal.Session{MaxAge: portal.DefaultSessionMaxAge}
	backoff := 0
	lastReady := false
	hasLastReady := false
	arpFailures := 0
	var lastRecovery time.Time

	for {
		if ctx.Err() != nil {
			return
		}
		cfg := a.loadGlobal()
		if !cfg.Enabled {
			a.printf("[giwifi-portal] 配置已禁用（enabled=0），停止守护\n")
			a.StopService(ctx)
			cancel()
			return
		}
		interval := EffectiveInterval(cfg.Interval)

		// 手动/定时强制重登：在账号自己的 goroutine 内执行，保证会话不被并发复用。
		select {
		case <-trigger:
			a.forceRelogin(ctx, cfg.BaseURL, acct, sess)
			if ctx.Err() != nil {
				return
			}
			_, stopped := waitForTrigger(ctx, trigger, time.Duration(interval)*time.Second)
			if stopped {
				return
			}
			continue
		default:
		}

		start := a.Now()
		ready, why := a.Net.IfaceReady(ctx, acct.Interface, cfg.BaseURL)
		if !ready && strings.Contains(why, "没有默认网关") {
			a.Net.EnsureDefaultRoute(ctx, acct.Interface)
			ready, why = a.Net.IfaceReady(ctx, acct.Interface, cfg.BaseURL)
		}
		if hasLastReady && ready != lastReady {
			a.policyApply(ctx)
		}
		lastReady = ready
		hasLastReady = true
		if !ready {
			if containsAny(why, "ARP", "网关", "路由") {
				arpFailures++
			} else {
				arpFailures = 0
			}
			now := a.Now()
			if arpFailures >= 3 && (lastRecovery.IsZero() || now.Sub(lastRecovery) >= 300*time.Second) {
				a.printf("[%s] 网关 ARP 连续 %d 次失败，尝试重启接口 %s\n", label, arpFailures, acct.Interface)
				a.Net.RecoverInterface(ctx, acct.Interface)
				arpFailures = 0
				lastRecovery = now
			}
			a.printf("[%s] %s，%d 秒后重试\n", label, why, interval)
			_, stopped := waitForTrigger(ctx, trigger, time.Duration(interval)*time.Second)
			if stopped {
				return
			}
			continue
		}
		arpFailures = 0

		state := onlineUnknown
		online, _, err := a.queryOnlineState(ctx, cfg.BaseURL, acct, sess)
		if err != nil {
			a.printf("[%s] 检查异常: %s\n", label, a.netErrorText(cfg.BaseURL, acct, err))
			state = onlineUnknown
		} else if online {
			state = onlineTrue
		} else {
			state = onlineFalse
		}
		if ctx.Err() != nil {
			return
		}
		dec := decideAfterCheck(state, backoff, cfg.Interval, a.RandIntn)
		backoff = dec.backoff
		delay := dec.delay

		switch state {
		case onlineFalse:
			a.printf("[%s] 掉线，尝试登录\n", label)
			ok, info, loginErr := a.doLogin(ctx, cfg.BaseURL, acct, sess)
			if loginErr != nil {
				if ctx.Err() != nil {
					return
				}
				a.printf("[%s] 登录异常: %s\n", label, a.netErrorText(cfg.BaseURL, acct, loginErr))
				fd := decideAfterLoginFailure(backoff, "异常")
				backoff = fd.backoff
				delay = fd.delay
			} else {
				resultText := "登录失败"
				if ok {
					resultText = "登录成功"
				}
				a.printf("[%s] %s: %s\n", label, resultText, info)
				a.recordLog(ok, info, "auto", label)
				if ok {
					backoff = 0
					a.policyApply(ctx)
				} else {
					fd := decideAfterLoginFailure(backoff, info)
					backoff = fd.backoff
					delay = fd.delay
					if fd.longLimit {
						a.printf("[%s] Portal 限制，等待 %d 分钟后重试\n", label, LongBackoffSeconds(info)/60)
					}
				}
			}
		case onlineTrue:
			backoff = 0
		default:
			a.printf("[%s] 检查失败（网络异常），稍后重试\n", label)
		}
		elapsed := a.Now().Sub(start)
		if elapsed < 0 {
			elapsed = 0
		}
		_, stopped := waitForTrigger(ctx, trigger, waitDuration(delay, elapsed))
		if stopped {
			return
		}
	}
}

// runIfaceRestartLoop 定时按配置时间重启各账号绑定的接口（同接口去重）。
func (a *App) runIfaceRestartLoop(ctx context.Context) {
	var trigger dailyTrigger
	check := func() {
		cfg := a.loadGlobal()
		if !trigger.due(a.Now(), cfg.IfaceRestartEnabled, cfg.IfaceRestartTime) {
			return
		}
		accounts := a.loadAccounts()
		seen := map[string]bool{}
		for _, acc := range accounts {
			iface := acc.Interface
			if iface == "" || seen[iface] {
				continue
			}
			seen[iface] = true
			if !config.ValidIfaceName(iface) {
				continue
			}
			a.printf("[giwifi-portal] 定时重启接口 %s\n", iface)
			if err := a.Net.RestartLink(ctx, iface); err != nil {
				a.printf("[giwifi-portal] 接口 %s 重启失败: %s\n", iface, err.Error())
				continue
			}
			a.printf("[giwifi-portal] 接口 %s 已重启\n", iface)
		}
	}
	check()
	ticker := time.NewTicker(a.RestartCheckPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

// runReloginScheduleLoop 按每日计划向账号触发通道投递强制重登事件，并加入随机间隔。
func (a *App) runReloginScheduleLoop(ctx context.Context, triggers map[string]chan struct{}) {
	var trigger dailyTrigger
	check := func() {
		cfg := a.loadGlobal()
		if !trigger.due(a.Now(), cfg.ReloginEnabled, cfg.ReloginTime) {
			return
		}
		accounts := a.loadAccounts()
		for i, acc := range accounts {
			var ch chan struct{}
			if acc.Interface != "" {
				ch = triggers[acc.Interface]
			}
			if ch == nil {
				ch = triggers[acc.Name]
			}
			if ch == nil {
				continue
			}
			a.printf("[giwifi-portal] 定时重登: %s\n", accountLabel(acc))
			select {
			case ch <- struct{}{}:
			default:
			}
			if i+1 < len(accounts) && cfg.ReloginJitter > 0 {
				jitter := a.RandIntn(cfg.ReloginJitter + 1)
				if err := a.Sleep(ctx, time.Duration(jitter)*time.Second); err != nil {
					return
				}
			}
		}
	}
	check()
	ticker := time.NewTicker(a.ReloginCheckPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

// runPolicySyncLoop 周期调用策略应用钩子，保持路由策略与账号健康状态同步。
func (a *App) runPolicySyncLoop(ctx context.Context) {
	ticker := time.NewTicker(a.PolicyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.policyApply(ctx)
		}
	}
}

// reloginTriggerDir 返回当前配置的手动重登队列目录。
func (a *App) reloginTriggerDir() string {
	dir := a.loadGlobal().ReloginTriggerDir
	if dir == "" {
		return "/tmp/giwifi-portal/relogin"
	}
	return dir
}

// enqueueRelogin 原子写入一个接口触发文件（tmp → rename），供守护 watchdog 消费。
func (a *App) enqueueRelogin(acct config.Account) bool {
	if !config.ValidIfaceName(acct.Interface) {
		return false
	}
	dir := a.reloginTriggerDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	target := filepath.Join(dir, acct.Interface)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte(acct.Interface), 0o644); err != nil {
		return false
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return false
	}
	return true
}

// runWatchdog 轮询手动重登目录并把文件名分发到对应账号 channel。
func (a *App) runWatchdog(ctx context.Context, triggers map[string]chan struct{}) {
	dir := a.reloginTriggerDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	// 启动时清空陈旧触发，避免重复执行上一次守护周期的请求。
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	scan := func() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasSuffix(name, ".tmp") || e.IsDir() {
				continue
			}
			path := filepath.Join(dir, name)
			if ch, ok := triggers[name]; ok {
				a.printf("[giwifi-portal] 收到重登请求: %s\n", name)
				select {
				case ch <- struct{}{}:
				default:
				}
			}
			_ = os.Remove(path)
		}
	}
	ticker := time.NewTicker(a.WatchdogInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			scan()
		}
	}
}

// Run 启动多账号守护：每账号独立 goroutine/会话，外加定时、策略同步与 watchdog goroutine。
// 响应 ctx 取消（main 中由 SIGINT/SIGTERM 转成 context cancel）并等待所有 goroutine 退出。
func (a *App) Run(ctx context.Context) error {
	cfg := a.loadGlobal()
	if !cfg.Enabled {
		a.printf("[giwifi-portal] 配置已禁用（enabled=0），停止守护\n")
		a.StopService(ctx)
		return nil
	}
	accounts := a.loadAccounts()
	if len(accounts) == 0 {
		a.printf("[giwifi-portal] 无已启用账号，退出\n")
		return nil
	}
	a.printf("[giwifi-portal] 启动 %d 个账号监控线程 + 定时接口重启/重登线程\n", len(accounts))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	triggers := make(map[string]chan struct{}, len(accounts)*2)
	accountChannels := make([]chan struct{}, len(accounts))
	for i, acc := range accounts {
		ch := make(chan struct{}, 1)
		accountChannels[i] = ch
		if acc.Interface != "" {
			triggers[acc.Interface] = ch
		}
		triggers[acc.Name] = ch
	}
	var wg sync.WaitGroup
	for i, acc := range accounts {
		wg.Add(1)
		go func(acc config.Account, ch chan struct{}) {
			defer wg.Done()
			a.runAccount(runCtx, cancel, acc, ch)
		}(acc, accountChannels[i])
	}
	wg.Add(4)
	go func() { defer wg.Done(); a.runIfaceRestartLoop(runCtx) }()
	go func() { defer wg.Done(); a.runReloginScheduleLoop(runCtx, triggers) }()
	go func() { defer wg.Done(); a.runPolicySyncLoop(runCtx) }()
	go func() { defer wg.Done(); a.runWatchdog(runCtx, triggers) }()
	<-runCtx.Done()
	if ctx.Err() != nil {
		a.printf("[giwifi-portal] 收到中断信号，退出\n")
	}
	cancel()
	wg.Wait()
	return nil
}
