//go:build !linux

package wifimanage

// acquireLock 在非 Linux 测试平台不提供跨进程锁；生产仅运行在 Linux。
func acquireLock(string) (func(), error) {
	return func() {}, nil
}
