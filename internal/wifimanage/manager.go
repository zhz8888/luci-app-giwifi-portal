// Package wifimanage 管理插件内 WiFi 上联（STA）的扫描、UCI 配置生成、应用、状态查询与恢复。
//
// 本包只操作插件保留前缀的 UCI 段（wireless 的 giwifi_sta_<wifi_wan段名> 与 network 的
// giwifi_wwan* 逻辑接口），不修改用户已有无线/网络配置。所有外部命令使用 argv 切片且带超时；
// WiFi 密码只经由 uci batch 的标准输入传入，不进入命令行参数、日志或错误信息。
package wifimanage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/netstate"
)

// maxCommandOutput 限制单条外部命令的 stdout 读取上限，避免异常输出耗尽内存。
const maxCommandOutput = 4 << 20

// 默认路径与超时常量。
const (
	defaultUCIPath      = "/etc/config/giwifi-portal"
	defaultLockPath     = "/run/giwifi-portal-wifi.lock"
	defaultWaitTimeout  = 45 * time.Second
	defaultPollInterval = time.Second
	uciTimeout          = 10 * time.Second
	reloadTimeout       = 30 * time.Second
	ifupTimeout         = 20 * time.Second
	ubusTimeout         = 5 * time.Second
	scanTimeout         = 15 * time.Second
)

// Runner 执行外部命令并返回标准输出。
// stdin 非 nil 时作为命令标准输入（用于 uci batch，避免把 WiFi 密码放进进程参数表）；
// timeout 为本次命令的时间预算；实现应响应调用方 ctx 的取消。
type Runner func(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error)

// Readiness 抽象既有接口就绪检查（生产使用 netstate.NetState.IfaceReady）。
type Readiness interface {
	IfaceReady(ctx context.Context, iface, portalURL string) (bool, string)
}

// Options 允许调用方替换依赖、路径与时间行为；零值字段使用生产默认值。
type Options struct {
	UCIPath      string
	WirelessPath string
	NetworkPath  string
	LockPath     string
	Runner       Runner
	Readiness    Readiness
	Sleep        func(ctx context.Context, d time.Duration) error
	Now          func() time.Time
	WaitTimeout  time.Duration
	PollInterval time.Duration
}

// Manager 是 WiFi 上联管理器；修改 UCI 的操作在进程内互斥并加跨进程文件锁。
type Manager struct {
	uciPath      string
	wirelessPath string
	networkPath  string
	lockPath     string
	runner       Runner
	readiness    Readiness
	sleep        func(ctx context.Context, d time.Duration) error
	now          func() time.Time
	waitTimeout  time.Duration
	pollInterval time.Duration
	opMu         sync.Mutex
	recoverMu    sync.Mutex
}

// CommandError 表示外部命令执行失败，保留命令名、参数与 stderr；绝不含 stdin 内容。
type CommandError struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

// Error 实现 error 接口并输出英文诊断（不包含可能含密码的标准输入）。
func (e *CommandError) Error() string {
	if e == nil {
		return ""
	}
	msg := "wifimanage: command " + e.Name
	for _, a := range e.Args {
		msg += " " + a
	}
	msg += " failed"
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	} else if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap 保留底层错误，便于 errors.Is/As 判定。
func (e *CommandError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// limitedWriter 限制命令输出总量，超过上限的部分丢弃。
type limitedWriter struct {
	w         *bytes.Buffer
	remaining int
}

// Write 实现 io.Writer；超限部分被有意丢弃但仍报告完整写入长度，避免 os/exec 报短写。
func (l *limitedWriter) Write(p []byte) (int, error) {
	original := len(p)
	if l.remaining <= 0 {
		return original, nil
	}
	if len(p) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.w.Write(p)
	l.remaining -= n
	if err != nil {
		return n, err
	}
	return original, nil
}

// runCommand 是默认 Runner：argv 切片执行、不拼 shell、捕获受限 stdout/stderr，并支持 stdin。
func runCommand(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: maxCommandOutput}
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: 64 << 10}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
	if err != nil {
		return stdout.Bytes(), &CommandError{
			Name:   name,
			Args:   args,
			Stderr: strings.TrimSpace(stderr.String()),
			Err:    err,
		}
	}
	return stdout.Bytes(), nil
}

// sleepContext 等待 d 并响应 ctx 取消。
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

// envOr 读取环境变量，未设置或为空时返回默认值。
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// New 用注入依赖构造 Manager；未提供的字段回退到生产默认值。
func New(opts Options) *Manager {
	uciPath := opts.UCIPath
	if uciPath == "" {
		uciPath = envOr("GIWIFI_UCI_PATH", defaultUCIPath)
	}
	dir := filepath.Dir(uciPath)
	m := &Manager{
		uciPath:      uciPath,
		wirelessPath: opts.WirelessPath,
		networkPath:  opts.NetworkPath,
		lockPath:     opts.LockPath,
		runner:       opts.Runner,
		readiness:    opts.Readiness,
		sleep:        opts.Sleep,
		now:          opts.Now,
		waitTimeout:  opts.WaitTimeout,
		pollInterval: opts.PollInterval,
	}
	if m.wirelessPath == "" {
		m.wirelessPath = filepath.Join(dir, "wireless")
	}
	if m.networkPath == "" {
		m.networkPath = filepath.Join(dir, "network")
	}
	if m.lockPath == "" {
		m.lockPath = defaultLockPath
	}
	if m.runner == nil {
		m.runner = runCommand
	}
	if m.readiness == nil {
		m.readiness = netstate.New()
	}
	if m.sleep == nil {
		m.sleep = sleepContext
	}
	if m.now == nil {
		m.now = time.Now
	}
	if m.waitTimeout <= 0 {
		m.waitTimeout = defaultWaitTimeout
	}
	if m.pollInterval <= 0 {
		m.pollInterval = defaultPollInterval
	}
	return m
}

// run 以超时执行外部命令。
func (m *Manager) run(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error) {
	return m.runner(ctx, timeout, stdin, name, args...)
}

// redact 把错误文本中的敏感值替换为 ***，避免密码进入输出或日志。
func redact(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "***")
		}
	}
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// findWAN 在投影列表中按段名查找 wifi_wan。
func findWAN(wans []config.WifiWAN, name string) (config.WifiWAN, bool) {
	for _, w := range wans {
		if w.Name == name {
			return w, true
		}
	}
	return config.WifiWAN{}, false
}

// validateNameArg 校验用户传入的 wifi_wan 段名，非法时返回稳定英文错误。
func validateNameArg(name string) error {
	if !config.ValidWifiWANSectionName(name) {
		return fmt.Errorf("invalid wifi_wan section name %q", name)
	}
	return nil
}

// withOpLock 获取进程内互斥锁与跨进程文件锁，执行 fn 后释放。
func (m *Manager) withOpLock(fn func() error) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	unlock, err := acquireLock(m.lockPath)
	if err != nil {
		return fmt.Errorf("failed to acquire WiFi configuration lock: %w", err)
	}
	defer unlock()
	return fn()
}
