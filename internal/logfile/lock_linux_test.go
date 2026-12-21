//go:build linux

package logfile

import (
	"path/filepath"
	"testing"
	"time"
)

// TestFileLockSerializesAcquires 验证独立锁文件上的 flock 会阻塞重叠写入。
func TestFileLockSerializesAcquires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "giwifi-portal.log.lock")
	unlock1, err := acquireFileLock(path)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func(), 1)
	go func() {
		unlock2, lockErr := acquireFileLock(path)
		if lockErr == nil {
			acquired <- unlock2
		}
	}()
	select {
	case unlock2 := <-acquired:
		unlock2()
		t.Fatal("首个锁未释放时第二个获取不应成功")
	case <-time.After(100 * time.Millisecond):
	}
	unlock1()
	select {
	case unlock2 := <-acquired:
		unlock2()
	case <-time.After(2 * time.Second):
		t.Fatal("首个锁释放后第二个获取应成功")
	}
}
