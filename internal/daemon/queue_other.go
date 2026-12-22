//go:build !linux

package daemon

import (
	"errors"
	"os"
	"path/filepath"
)

// queueDir 是非 Linux 测试环境的队列目录句柄。
type queueDir struct{ path string }

// openQueueDir 在非 Linux 平台创建并使用普通目录（生产仅支持 Linux）。
func openQueueDir(path string) (*queueDir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, errors.New("relogin queue path is not a regular directory")
	}
	return &queueDir{path: path}, nil
}

// Close 对普通目录句柄无操作。
func (d *queueDir) Close() error { return nil }

// ReadDir 读取目录条目。
func (d *queueDir) ReadDir() ([]os.DirEntry, error) { return os.ReadDir(d.path) }

// Remove 删除目录内指定文件。
func (d *queueDir) Remove(name string) error {
	return os.Remove(filepath.Join(d.path, filepath.Base(name)))
}
