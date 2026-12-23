package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/netstate"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/wifimanage"
)

// defaultUCIPath 是未设置 GIWIFI_UCI_PATH 时读取的默认 UCI 配置路径。
const defaultUCIPath = "/etc/config/giwifi-portal"

// HTTPClient 抽象认证所需的 HTTP/TCP 传输能力；生产使用 *transport.Client，测试可注入桩。
type HTTPClient interface {
	Do(ctx context.Context, req transport.Request) (*transport.Response, error)
	ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error
}

// NetAPI 抽象接口状态/恢复命令；生产使用 *netstate.NetState，测试可注入桩。
type NetAPI interface {
	IfaceMAC(iface string) string
	IfaceIPv4(iface string) string
	IfaceReady(ctx context.Context, iface, portalURL string) (bool, string)
	EnsureDefaultRoute(ctx context.Context, iface string) bool
	RecoverInterface(ctx context.Context, iface string) (executed bool, err error)
	WaitIfaceReady(ctx context.Context, iface, portalURL string, timeout time.Duration) (bool, string)
	RestartLink(ctx context.Context, iface string) error
}

// Options 允许测试替换时钟、随机数、子进程与网络依赖。零值 Options 生成生产配置。
type Options struct {
	UCIPath         string
	LogPath         string
	Out             io.Writer
	Client          HTTPClient
	Net             NetAPI
	Wifi            WifiManager
	Logger          *logfile.Logger
	Now             func() time.Time
	Sleep           func(ctx context.Context, d time.Duration) error
	RandIntn        func(n int) int
	Exec            func(ctx context.Context, name string, args ...string) ([]byte, error)
	IsDaemonRunning func() bool
	StopService     func(ctx context.Context)
	PolicyApply     func(ctx context.Context)
	// WaitTrigger 抽象账号循环的触发等待，默认使用 waitForTrigger；测试可注入以加速连续失败场景。
	WaitTrigger func(ctx context.Context, trigger chan struct{}, timeout time.Duration) (hit bool, stopped bool)

	// 以下周期默认值与参考实现一致，测试可缩短。
	WatchdogInterval   time.Duration
	PolicyInterval     time.Duration
	RestartCheckPeriod time.Duration
	ReloginCheckPeriod time.Duration
}

// App 是认证业务与守护进程的共享依赖容器；所有运行期可变状态在各 goroutine 内局部持有。
type App struct {
	UCIPath         string
	Out             io.Writer
	Client          HTTPClient
	Net             NetAPI
	Wifi            WifiManager
	Logger          *logfile.Logger
	Now             func() time.Time
	Sleep           func(ctx context.Context, d time.Duration) error
	RandIntn        func(n int) int
	Exec            func(ctx context.Context, name string, args ...string) ([]byte, error)
	IsDaemonRunning func() bool
	StopService     func(ctx context.Context)
	PolicyApply     func(ctx context.Context)
	WaitTrigger     func(ctx context.Context, trigger chan struct{}, timeout time.Duration) (hit bool, stopped bool)

	WatchdogInterval   time.Duration
	PolicyInterval     time.Duration
	RestartCheckPeriod time.Duration
	ReloginCheckPeriod time.Duration

	// recoveryMu 与 netstate 内部的恢复互斥独立；这里用于测试桩/强制重登路径的串行保护。
	recoveryMu sync.Mutex
}

// sleepContext 睡眠 d，若 context 提前结束则立即返回其错误。
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// defaultExec 使用带 context 的命令执行函数运行外部 argv，并返回其输出。
func defaultExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.Output()
}

// envOr 读取环境变量，未设置或为空时返回默认值。
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// NewApp 构造生产/测试应用对象。
func NewApp(opts Options) *App {
	ucipath := opts.UCIPath
	if ucipath == "" {
		ucipath = envOr("GIWIFI_UCI_PATH", defaultUCIPath)
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	a := &App{
		UCIPath:            ucipath,
		Out:                out,
		Logger:             opts.Logger,
		Net:                opts.Net,
		Wifi:               opts.Wifi,
		Client:             opts.Client,
		Now:                opts.Now,
		Sleep:              opts.Sleep,
		RandIntn:           opts.RandIntn,
		Exec:               opts.Exec,
		IsDaemonRunning:    opts.IsDaemonRunning,
		StopService:        opts.StopService,
		PolicyApply:        opts.PolicyApply,
		WaitTrigger:        opts.WaitTrigger,
		WatchdogInterval:   opts.WatchdogInterval,
		PolicyInterval:     opts.PolicyInterval,
		RestartCheckPeriod: opts.RestartCheckPeriod,
		ReloginCheckPeriod: opts.ReloginCheckPeriod,
	}
	if a.Net == nil {
		a.Net = netstate.New()
	}
	if a.Wifi == nil {
		a.Wifi = wifimanage.New(wifimanage.Options{UCIPath: ucipath, Readiness: a.Net})
	}
	if a.Client == nil {
		ipv4 := a.Net.IfaceIPv4
		a.Client = transport.New(transport.Options{InterfaceIPv4: ipv4})
	}
	if a.Logger == nil {
		logPath := opts.LogPath
		if logPath == "" {
			logPath = logfile.LogPathFromEnv()
		}
		a.Logger = logfile.New(logPath)
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	if a.Sleep == nil {
		a.Sleep = sleepContext
	}
	if a.RandIntn == nil {
		a.RandIntn = rand.Intn
	}
	if a.Exec == nil {
		a.Exec = defaultExec
	}
	if a.IsDaemonRunning == nil {
		a.IsDaemonRunning = daemonRunning
	}
	if a.StopService == nil {
		a.StopService = func(ctx context.Context) {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, _ = a.Exec(c, "/etc/init.d/giwifi-portal", "stop")
		}
	}
	if a.PolicyApply == nil {
		a.PolicyApply = func(ctx context.Context) {
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			_, _ = a.Exec(c, "/usr/sbin/giwifi-policy", "apply")
		}
	}
	if a.WaitTrigger == nil {
		a.WaitTrigger = waitForTrigger
	}
	if a.WatchdogInterval <= 0 {
		a.WatchdogInterval = time.Second
	}
	if a.PolicyInterval <= 0 {
		a.PolicyInterval = 30 * time.Second
	}
	if a.RestartCheckPeriod <= 0 {
		a.RestartCheckPeriod = 30 * time.Second
	}
	if a.ReloginCheckPeriod <= 0 {
		a.ReloginCheckPeriod = 20 * time.Second
	}
	return a
}

// printf 按公式格式向应用输出写入。
func (a *App) printf(format string, args ...any) {
	fmt.Fprintf(a.Out, format, args...)
}

// println 向应用输出写入一行。
func (a *App) println(args ...any) {
	fmt.Fprintln(a.Out, args...)
}

// loadGlobal 从 UCI 配置加载全局配置段。
func (a *App) loadGlobal() config.GlobalConfig {
	return config.LoadGlobal(a.UCIPath)
}

// loadAccounts 加载启用的账号并输出与参考实现一致的告警。
func (a *App) loadAccounts() []config.Account {
	accounts, warnings := config.LoadAccountsReport(a.UCIPath)
	for _, w := range warnings {
		a.println(w)
	}
	return accounts
}

// policyApply 调用注入的策略应用钩子（生产环境触发 giwifi-policy apply）。
func (a *App) policyApply(ctx context.Context) {
	if a.PolicyApply != nil {
		a.PolicyApply(ctx)
	}
}

// accountLabel 返回脱敏后的账号标签（附绑定接口），不暴露完整手机号/用户名与匿名段名。
func accountLabel(acc config.Account) string {
	label := acc.Username
	if label == "" {
		label = acc.Name
	}
	label = logfile.MaskAccount(label)
	if acc.Interface != "" {
		label += " (" + acc.Interface + ")"
	} else if acc.WifiWAN != "" {
		label += " (wifi:" + acc.WifiWAN + ")"
	}
	return label
}

// accountUA 按账号的终端类型或自定义 UA 生成请求 User-Agent。
func accountUA(acc config.Account) string {
	return portal.UserAgent(acc.DeviceType, acc.DeviceUA)
}

// accountMAC 查询账号绑定接口的 MAC 地址。
func (a *App) accountMAC(acc config.Account) string {
	return a.Net.IfaceMAC(acc.Interface)
}

// ifaceReady 检查账号接口是否就绪并返回不可用原因。
func (a *App) ifaceReady(ctx context.Context, iface, baseURL string) (bool, string) {
	return a.Net.IfaceReady(ctx, iface, baseURL)
}

// ensureDefaultRoute 确保绑定接口具有可用默认路由。
func (a *App) ensureDefaultRoute(ctx context.Context, iface string) {
	if iface == "" {
		return
	}
	_ = a.Net.EnsureDefaultRoute(ctx, iface)
}

// recordLog 写认证日志；日志失败不影响业务。
func (a *App) recordLog(ok bool, info, action, label string) {
	if a.Logger != nil {
		a.Logger.Write(ok, info, action, label)
	}
}

// runCommand 在给定超时内执行 argv 子进程，返回 stdout 与错误（不拼 shell）。
func (a *App) runCommand(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return a.Exec(c, name, args...)
}

// exitError 判断错误是否只是子进程非零退出（参考 Python 不检查这些返回码）。
func exitError(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee)
}

// daemonProcessArgs 判断 /proc/<pid>/cmdline 的参数数组是否属于真正的守护进程：
// argv[0] 的可执行文件 basename 必须是 giwifi-portal，且未传子命令（默认 run）或首个参数恰为 run。
// 不能用整条 cmdline 的子串/正则匹配，否则 `giwifi-portal login run`（账号标识叫 run）
// 或路径含 /run/ 的其他进程都会被误认为守护进程。
func daemonProcessArgs(args []string) bool {
	if len(args) < 1 {
		return false
	}
	if filepath.Base(args[0]) != "giwifi-portal" {
		return false
	}
	return len(args) == 1 || args[1] == "run"
}

// daemonRunning 扫描 /proc 查找已在运行的 giwifi-portal（无参默认 run 或显式 run；非 Linux 没有 /proc 返回 false）。
func daemonRunning() bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	self := os.Getpid()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		trimmed := strings.TrimRight(string(raw), "\x00")
		args := strings.Split(strings.ToValidUTF8(trimmed, ""), "\x00")
		if daemonProcessArgs(args) {
			return true
		}
	}
	return false
}
