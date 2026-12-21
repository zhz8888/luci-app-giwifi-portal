//go:build !linux

package logfile

// acquireFileLock 在非 Linux 测试平台不提供跨进程锁；生产仅运行在 Linux。
func acquireFileLock(string) (func(), error) {
	return func() {}, nil
}
