//go:build linux

package daemon

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// queueDir 通过已打开的目录文件描述符访问重登队列，避免检查后被替换符号链接。
type queueDir struct {
	fd   int
	path string
}

// openQueueDir 创建并打开仅当前用户可控制的队列目录。
// O_NOFOLLOW 拒绝末级符号链接，Fstat 校验属主与写权限；后续操作都走稳定 fd。
func openQueueDir(path string) (*queueDir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to safely open relogin queue directory: %w", err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	if st.Uid != uint32(os.Geteuid()) || st.Mode&0o022 != 0 {
		_ = syscall.Close(fd)
		return nil, errors.New("relogin queue directory must be owned by the current user and not be group- or world-writable")
	}
	return &queueDir{fd: fd, path: "/proc/self/fd/" + strconv.Itoa(fd)}, nil
}

// Close 关闭队列目录描述符。
func (d *queueDir) Close() error {
	if d == nil || d.fd < 0 {
		return nil
	}
	err := syscall.Close(d.fd)
	d.fd = -1
	return err
}

// ReadDir 通过已打开的 fd 读取目录，不重新解析原路径。
func (d *queueDir) ReadDir() ([]os.DirEntry, error) { return os.ReadDir(d.path) }

// Remove 通过 fd 相对删除一个普通文件或空目录。
func (d *queueDir) Remove(name string) error { return syscall.Unlinkat(d.fd, name) }
