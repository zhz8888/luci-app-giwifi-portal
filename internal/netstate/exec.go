// Package netstate 封装 OpenWrt 接口/路由/邻居状态查询与恢复操作。
//
// 对应 Python 参考实现中的 _get_iface_mac/_iface_ipv4/_route_dev/_iface_gateway/
// _neighbor_state/_iface_ready/_netifd_* /_ensure_default_route/_recover_interface/
// _wait_iface_ready/_iface_restart 等函数。所有外部命令：
//   - 使用 argv 切片，绝不拼接 shell；
//   - 每个命令带 context 超时；
//   - 接口名先过白名单校验，杜绝路径穿越与选项注入；
//   - 命令缺失/权限不足/输出非法都返回稳定的零值，不 panic。
//
// 所有外部命令均可通过 Env.Runner 注入，测试不依赖 root 与真实网络。
package netstate

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// Runner 执行一个外部命令并返回标准输出。
// timeout 是本次命令的时间预算（实现方应再叠加 ctx 的取消）。
// 命令不存在时应返回可通过 errors.Is(err, exec.ErrNotFound) 判定的错误。
type Runner func(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error)

// Env 是可注入的依赖集合；零值字段使用默认实现。
type Env struct {
	// Runner 执行外部命令；nil 时使用 os/exec（argv 切片，不拼 shell）。
	Runner Runner
	// SysClassNet 是网络接口 sysfs 根目录；空时取 /sys/class/net。
	SysClassNet string
	// IPv4 返回接口 IPv4 地址；nil 时用标准库实现。
	IPv4 func(iface string) string
	// Sleep 等待指定时长并响应 ctx 取消；nil 时用可取消的定时器。
	Sleep func(ctx context.Context, d time.Duration)
	// Now 返回当前时间（用于 WaitIfaceReady 的截止判断）；nil 时用 time.Now。
	Now func() time.Time
}

// 默认参数。
const (
	// defaultSysClassNet 是 Linux 网络接口 sysfs 根目录。
	defaultSysClassNet = "/sys/class/net"
	// maxCommandOutput 限制单条命令输出上限，避免异常输出撑爆内存。
	maxCommandOutput = 4 << 20
	// routeTimeout 是 ip route/neigh 查询超时（与参考实现 3s 一致）。
	routeTimeout = 3 * time.Second
	// ubusTimeout 是 ubus 调用超时（与参考实现 5s 一致）。
	ubusTimeout = 5 * time.Second
	// linkTimeout 是 ip link 操作超时（参考实现 5s）。
	linkTimeout = 5 * time.Second
	// restartTimeout 是定时重启接口的 ip link 超时（参考实现 10s）。
	restartTimeout = 10 * time.Second
	// ifdownTimeout 是 ifdown/ifup 超时（参考实现 20s）。
	ifdownTimeout = 20 * time.Second
	// pingTimeout 是单次 ICMP 探测超时（参考实现 3s）。
	pingTimeout = 3 * time.Second
	// waitInterval 是 WaitIfaceReady 的重试间隔（参考实现 2s）。
	waitInterval = 2 * time.Second
)

// ErrInvalidIface 表示接口名非法（含路径穿越/选项注入风险）。
var ErrInvalidIface = errors.New("netstate: invalid interface name")

// CmdError 表示外部命令执行失败，保留命令名、参数与 stderr 便于排障。
type CmdError struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

// Error 实现 error 接口。
func (e *CmdError) Error() string {
	if e == nil {
		return ""
	}
	msg := "netstate: command " + e.Name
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

// Unwrap 保留底层错误。
func (e *CmdError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// commandMissing 判定命令是否根本不存在（含 exec.ErrNotFound）。
func commandMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var ce *CmdError
	if errors.As(err, &ce) {
		return errors.Is(ce.Err, exec.ErrNotFound)
	}
	return false
}
