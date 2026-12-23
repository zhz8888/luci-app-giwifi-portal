//go:build linux

package wifimanage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// acquireLock 在独立锁文件上获取跨进程排他锁，串行化 CLI 与守护进程的 WiFi 配置变更。
// 锁目录必须为当前用户所有且组/其他用户不可写；通过已打开的目录 fd 打开锁文件并拒绝符号链接，
// 锁文件本身也必须是当前用户所有的普通文件且不可被组/其他用户写入。
func acquireLock(path string) (func(), error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if base == "" || base == "." || base == ".." {
		return nil, errors.New("invalid WiFi lock path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to prepare WiFi lock directory: %w", err)
	}
	dirfd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to safely open WiFi lock directory: %w", err)
	}
	var dst syscall.Stat_t
	if err := syscall.Fstat(dirfd, &dst); err != nil {
		_ = syscall.Close(dirfd)
		return nil, err
	}
	if dst.Uid != uint32(os.Geteuid()) || dst.Mode&0o022 != 0 {
		_ = syscall.Close(dirfd)
		return nil, errors.New("WiFi lock directory must be owned by the current user and not group- or world-writable")
	}
	fd, err := syscall.Open("/proc/self/fd/"+strconv.Itoa(dirfd)+"/"+base, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	_ = syscall.Close(dirfd)
	if err != nil {
		return nil, fmt.Errorf("failed to open WiFi lock file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = f.Close()
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Mode&0o022 != 0 {
		_ = f.Close()
		return nil, errors.New("WiFi lock file must be a regular file owned by the current user and not group- or world-writable")
	}
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
