package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/netstate"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
)

// waitForTrigger 最多等待 timeout；若期间收到手动/定时重登信号或 context 取消则提前返回。
// 与参考实现一致：等待函数不消费/清除触发信号，由账号循环顶部负责消费，避免丢触发。
func waitForTrigger(ctx context.Context, trigger chan struct{}, timeout time.Duration) (hit bool, stopped bool) {
	if timeout < time.Second {
		timeout = time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, true
	case <-trigger:
		// channel 的接收会消费令牌，必须立即归还；channel 容量为 1，新发送者
		// 若已填入令牌则归还失败也无妨，下一轮顶部仍能收到一个待处理事件。
		select {
		case trigger <- struct{}{}:
		default:
		}
		return true, false
	case <-timer.C:
		return false, false
	}
}

// runAccount 是单账号监控循环：定期检查、掉线重登、定时重启接口并响应强制重登触发。
// 绑定 wifi_wan 的账号在每个周期按 netifd 当前 l3_device 动态解析出接口；解析失败、
// 无 IPv4、无路由或 ARP 异常都累计失败并通过 netifd 逻辑接口 ifdown/ifup 恢复，绝不退化为默认路由认证。
func (a *App) runAccount(ctx context.Context, cancel context.CancelFunc, acct config.Account, trigger chan struct{}) {
	label := accountLabel(acct)
	startCfg := a.loadGlobal()
	a.printf("[giwifi-portal] Starting account monitor: %s interval=%ds account=%s\n", label, startCfg.Interval, logfile.MaskAccount(acct.Username))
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
			a.printf("[giwifi-portal] Configuration disabled (enabled=0); stopping daemon\n")
			a.StopService(ctx)
			cancel()
			return
		}
		interval := EffectiveInterval(cfg.Interval)

		// 手动/定时强制重登：在账号自己的 goroutine 内执行，保证会话不被并发复用。
		select {
		case <-trigger:
			resolved, reason, ok := a.resolveAccount(ctx, acct)
			if !ok {
				a.printf("[%s] Warning: %s\n", accountLabel(acct), reason)
			} else {
				label = accountLabel(resolved)
				a.forceRelogin(ctx, cfg.BaseURL, resolved, sess)
			}
			if ctx.Err() != nil {
				return
			}
			_, stopped := a.WaitTrigger(ctx, trigger, time.Duration(interval)*time.Second)
			if stopped {
				return
			}
			continue
		default:
		}

		start := a.Now()
		current := acct
		var ready bool
		var why string
		if acct.WifiWAN != "" {
			resolved, reason, ok := a.resolveAccount(ctx, acct)
			if ok {
				current = resolved
				label = accountLabel(current)
				ready, why = a.Net.IfaceReady(ctx, current.Interface, cfg.BaseURL)
			} else {
				label = accountLabel(acct)
				ready, why = false, reason
			}
		} else {
			label = accountLabel(acct)
			ready, why = a.Net.IfaceReady(ctx, acct.Interface, cfg.BaseURL)
		}
		// WiFi 账号解析失败时 current.Interface 为空，绝不能借此用空接口重查 IfaceReady（会把未就绪误判为就绪）。
		if !ready && netstate.IsMissingDefaultGateway(why) && (acct.WifiWAN == "" || current.Interface != "") {
			a.Net.EnsureDefaultRoute(ctx, current.Interface)
			ready, why = a.Net.IfaceReady(ctx, current.Interface, cfg.BaseURL)
		}
		if hasLastReady && ready != lastReady {
			a.policyApply(ctx)
		}
		lastReady = ready
		hasLastReady = true
		if !ready {
			recoverable := netstate.IsGatewayOrRouteFailure(why)
			if acct.WifiWAN != "" {
				// 无线上联的关联失败（无 l3_device）、DHCP 失败（无 IPv4）、路由或接口缺失都可通过逻辑接口重启恢复。
				recoverable = true
			}
			if recoverable {
				arpFailures++
			} else {
				arpFailures = 0
			}
			now := a.Now()
			if arpFailures >= 3 && (lastRecovery.IsZero() || now.Sub(lastRecovery) >= 300*time.Second) {
				if acct.WifiWAN != "" {
					a.printf("[%s] WiFi uplink %s unavailable %d consecutive times (%s); attempting to restart its network interface\n", label, acct.WifiWAN, arpFailures, why)
					if a.Wifi == nil {
						a.printf("[%s] WiFi manager is unavailable; cannot recover uplink %s\n", label, acct.WifiWAN)
					} else if executed, err := a.Wifi.Recover(ctx, acct.WifiWAN); !executed {
						a.printf("[%s] WiFi uplink %s recovery was already performed by another operation; keeping failure count %d\n", label, acct.WifiWAN, arpFailures)
					} else if err != nil {
						a.printf("[%s] WiFi uplink %s recovery failed: %s\n", label, acct.WifiWAN, err.Error())
					} else {
						arpFailures = 0
						lastRecovery = now
					}
				} else {
					a.printf("[%s] Gateway ARP failed %d consecutive times; attempting to restart interface %s\n", label, arpFailures, acct.Interface)
					executed, err := a.Net.RecoverInterface(ctx, acct.Interface)
					if !executed {
						a.printf("[%s] Interface %s recovery was already performed by another account; keeping failure count %d\n", label, acct.Interface, arpFailures)
					} else if err != nil {
						a.printf("[%s] Interface %s recovery failed: %s\n", label, acct.Interface, err.Error())
					} else {
						arpFailures = 0
						lastRecovery = now
					}
				}
			}
			a.printf("[%s] %s; retrying in %d seconds\n", label, why, interval)
			_, stopped := a.WaitTrigger(ctx, trigger, time.Duration(interval)*time.Second)
			if stopped {
				return
			}
			continue
		}
		arpFailures = 0

		state := onlineUnknown
		online, _, err := a.queryOnlineState(ctx, cfg.BaseURL, current, sess)
		if err != nil {
			a.printf("[%s] Check error: %s\n", label, a.netErrorText(cfg.BaseURL, current, err))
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
			a.printf("[%s] Offline; attempting login\n", label)
			ok, info, loginErr := a.doLogin(ctx, cfg.BaseURL, current, sess)
			if loginErr != nil {
				if ctx.Err() != nil {
					return
				}
				a.printf("[%s] Login error: %s\n", label, a.netErrorText(cfg.BaseURL, current, loginErr))
				fd := decideAfterLoginFailure(backoff, loginFailureNetwork)
				backoff = fd.backoff
				delay = fd.delay
			} else {
				resultText := "Login failed"
				if ok {
					resultText = "Login succeeded"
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
						a.printf("[%s] Portal restriction; waiting %d minutes before retry\n", label, LongBackoffSeconds(info)/60)
					}
				}
			}
		case onlineTrue:
			backoff = 0
		default:
			a.printf("[%s] Check failed (network error); retrying later\n", label)
		}
		elapsed := a.Now().Sub(start)
		if elapsed < 0 {
			elapsed = 0
		}
		_, stopped := a.WaitTrigger(ctx, trigger, waitDuration(delay, elapsed))
		if stopped {
			return
		}
	}
}

// runIfaceRestartLoop 定时按配置时间重启各账号绑定的接口（同接口去重）。
// 绑定 wifi_wan 的账号通过管理器的 netifd 逻辑接口 ifdown/ifup 重启，不使用会中断 AP 的 ip link 或 wifi reload。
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
			if acc.WifiWAN != "" {
				key := "wifi:" + acc.WifiWAN
				if seen[key] {
					continue
				}
				seen[key] = true
				a.printf("[giwifi-portal] Scheduled WiFi uplink restart: %s\n", acc.WifiWAN)
				if a.Wifi == nil {
					a.printf("[giwifi-portal] WiFi uplink %s restart failed: WiFi manager is unavailable\n", acc.WifiWAN)
					continue
				}
				executed, err := a.Wifi.Recover(ctx, acc.WifiWAN)
				if !executed {
					a.printf("[giwifi-portal] WiFi uplink %s restart skipped: another recovery is in progress\n", acc.WifiWAN)
					continue
				}
				if err != nil {
					a.printf("[giwifi-portal] WiFi uplink %s restart failed: %s\n", acc.WifiWAN, err.Error())
					continue
				}
				a.printf("[giwifi-portal] WiFi uplink %s restarted\n", acc.WifiWAN)
				continue
			}
			iface := acc.Interface
			if iface == "" || seen[iface] {
				continue
			}
			seen[iface] = true
			if !config.ValidIfaceName(iface) {
				continue
			}
			a.printf("[giwifi-portal] Scheduled interface restart: %s\n", iface)
			if err := a.Net.RestartLink(ctx, iface); err != nil {
				a.printf("[giwifi-portal] Interface %s restart failed: %s\n", iface, err.Error())
				continue
			}
			a.printf("[giwifi-portal] Interface %s restarted\n", iface)
		}
	}
	ticker := time.NewTicker(a.RestartCheckPeriod)
	defer ticker.Stop()
	check()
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
			key, ok := reloginQueueKey(acc)
			if !ok {
				continue
			}
			ch := triggers[key]
			if ch == nil {
				continue
			}
			a.printf("[giwifi-portal] Scheduled relogin: %s\n", accountLabel(acc))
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
		return "/run/giwifi-portal/relogin"
	}
	return dir
}

// accountQueuePrefix 是账号级队列键的保留前缀，含接口名校验不允许的 '='，不会与接口名冲突。
const accountQueuePrefix = "=account="

// queueTempPrefix 是入队临时文件的保留前缀，含接口名校验不允许的 '=' 且以 '.' 开头；
// 以它为前缀的名称不可能是 isQueueEntryName 认可的最终触发键，避免合法接口名（包括以 .tmp 结尾的名称）
// 被临时文件规则误判。
const queueTempPrefix = ".=tmp="

// queueTempStaleAfter 是启动清理孤儿临时文件的最小年龄；仍在写入的 CLI
// 临时文件通常只存在很短时间，不能因守护刚启动就将其删除。
const queueTempStaleAfter = time.Minute

// accountQueueKey 把无绑定接口的账号段名散列为固定长度、无路径语义的队列键。
func accountQueueKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return accountQueuePrefix + hex.EncodeToString(sum[:])
}

// reloginQueueKey 为账号生成稳定队列键：有接口用接口名，无接口用散列后的账号名。
// 它替代旧版把接口名和账号名混写在同一 map 的做法，键不能发生命名空间碰撞。
func reloginQueueKey(acct config.Account) (string, bool) {
	if acct.Interface != "" {
		if !config.ValidIfaceName(acct.Interface) {
			return "", false
		}
		return acct.Interface, true
	}
	if acct.Name == "" {
		return "", false
	}
	return accountQueueKey(acct.Name), true
}

// isQueueEntryName 只接受本插件定义的安全队列键；其它名称一律不动。
func isQueueEntryName(name string) bool {
	if strings.HasPrefix(name, accountQueuePrefix) {
		digest := strings.TrimPrefix(name, accountQueuePrefix)
		if len(digest) != sha256.Size*2 {
			return false
		}
		_, err := hex.DecodeString(digest)
		return err == nil
	}
	return config.ValidIfaceName(name)
}

// isQueueTempName 判断创建中的临时文件是否由本插件按 queueTempPrefix + <队列键> + '=' + 随机后缀命名；
// 只识别本插件的新临时命名，不以未知文件或合法最终触发键冒险清理。
func isQueueTempName(name string) bool {
	if !strings.HasPrefix(name, queueTempPrefix) {
		return false
	}
	body := strings.TrimPrefix(name, queueTempPrefix)
	sep := strings.LastIndexByte(body, '=')
	if sep <= 0 || sep >= len(body)-1 {
		return false
	}
	if body[sep+1:] == "" {
		return false
	}
	return isQueueEntryName(body[:sep])
}

// enqueueRelogin 用唯一临时文件加原子 rename 写入一个队列键，供账号自己的 watchdog 消费。
// 目录必须为当前用户所有且组/其他用户不可写；写入、rename 与删除均基于已打开的目录句柄。
func (a *App) enqueueRelogin(acct config.Account) bool {
	key, ok := reloginQueueKey(acct)
	if !ok {
		return false
	}
	q, err := openQueueDir(a.reloginTriggerDir())
	if err != nil {
		return false
	}
	defer q.Close()
	tmp, err := os.CreateTemp(q.path, queueTempPrefix+key+"=*")
	if err != nil {
		return false
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(key); err != nil {
		_ = tmp.Close()
		return false
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return false
	}
	if err := tmp.Close(); err != nil {
		return false
	}
	target := filepath.Join(q.path, key)
	if err := os.Rename(tmpName, target); err != nil {
		// 另一并发写方可能已把同一键的触发文件原子发布；目标已存在即视为入队成功。
		if _, statErr := os.Lstat(target); statErr == nil {
			return true
		}
		return false
	}
	return true
}

// runWatchdog 轮询手动重登目录并把安全队列键分发到对应账号 channel。
func (a *App) runWatchdog(ctx context.Context, triggers map[string]chan struct{}) {
	q, err := openQueueDir(a.reloginTriggerDir())
	if err != nil {
		a.printf("[giwifi-portal] Relogin queue unavailable: %s\n", err.Error())
		return
	}
	defer q.Close()
	// 启动时只清理本插件命名格式且已超过安全年龄的孤儿临时文件，保留任何未知条目。
	// 已原子发布的队列键必须留给下面的 scan 投递：CLI 在新实例启动后可能已看到
	// 守护进程并成功入队，若无条件删除最终文件会丢失“已提交”的重登请求。
	if entries, err := q.ReadDir(); err == nil {
		now := a.Now()
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !isQueueTempName(name) {
				continue
			}
			info, infoErr := e.Info()
			if infoErr != nil || now.Sub(info.ModTime()) < queueTempStaleAfter {
				continue
			}
			_ = q.Remove(name)
		}
	}
	scan := func() {
		entries, err := q.ReadDir()
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			// 临时文件使用含 '=' 的保留前缀，isQueueEntryName 不会接受它；
			// 最终触发键即使以 .tmp 结尾也必须正常分发。
			if e.IsDir() || !isQueueEntryName(name) {
				continue
			}
			if ch, ok := triggers[name]; ok {
				a.printf("[giwifi-portal] Relogin request received: %s\n", name)
				select {
				case ch <- struct{}{}:
				default:
				}
			}
			_ = q.Remove(name)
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
		a.printf("[giwifi-portal] Configuration disabled (enabled=0); stopping daemon\n")
		a.StopService(ctx)
		return nil
	}
	accounts := a.loadAccounts()
	if len(accounts) == 0 {
		a.printf("[giwifi-portal] No enabled accounts; exiting\n")
		return nil
	}
	a.applyWifiAtStartup(ctx, cfg.BaseURL)
	a.printf("[giwifi-portal] Starting %d account monitor goroutines + scheduled interface restart/relogin goroutines\n", len(accounts))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	triggers := make(map[string]chan struct{}, len(accounts)*2)
	accountChannels := make([]chan struct{}, len(accounts))
	for i, acc := range accounts {
		ch := make(chan struct{}, 1)
		accountChannels[i] = ch
		if key, ok := reloginQueueKey(acc); ok {
			triggers[key] = ch
		}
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
		a.printf("[giwifi-portal] Interrupt signal received; exiting\n")
	}
	cancel()
	wg.Wait()
	return nil
}
