//go:build !linux

package transport

import "syscall"

// platformControl 在非 Linux 平台返回 nil，表示忽略出接口绑定。
//
// 参考实现只在存在 socket.SO_BINDTODEVICE 时绑定（即仅 Linux）；其他平台
// （含现有 Python 端到端测试所用的 Windows）直接走系统默认出口。
// 这里保持同样行为：Interface 非空不视为错误，也不会尝试绑定。
func platformControl(iface string) func(network, address string, c syscall.RawConn) error {
	return nil
}
