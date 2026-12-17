//go:build linux

package transport

import "syscall"

// soBindToDevice 是 Linux SO_BINDTODEVICE 的选项号。
// 标准库 syscall 已在各 linux 架构定义同名常量，这里保留别名以便文档与测试
// 明确数值（Linux 全部架构均为 0x19 = 25）；若某架构缺失可退化为字面量 25。
const soBindToDevice = syscall.SO_BINDTODEVICE

// platformControl 返回按出接口绑定的连接控制函数。
//
// net.Dialer.Control 在真正 connect 之前被调用，因此在其中设置
// SO_BINDTODEVICE 可以让该 socket 的 SYN 从指定接口发出，这正是参考实现
// 通过替换 http.client._create_connection 达到的效果。
// 绑定失败必须返回错误：多 WAN 下回退默认路由会把认证请求从另一条 WAN 发出，
// Portal 会把它当成同账号异常来源并限流。
func platformControl(iface string) func(network, address string, c syscall.RawConn) error {
	if iface == "" {
		return nil
	}
	return func(network, address string, c syscall.RawConn) error {
		var sockErr error
		if err := c.Control(func(fd uintptr) {
			// SO_BINDTODEVICE 期望 C 字符串语义，显式补 "\x00" 终止符，
			// 避免 SetsockoptString 按原始长度下发导致内核截断差异。
			sockErr = syscall.SetsockoptString(
				int(fd), syscall.SOL_SOCKET, soBindToDevice, iface+"\x00")
		}); err != nil {
			return &BindError{Interface: iface, Err: err}
		}
		if sockErr != nil {
			return &BindError{Interface: iface, Err: sockErr}
		}
		return nil
	}
}
