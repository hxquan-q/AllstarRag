//go:build unix

package singletenant

import (
	"fmt"
	"os"
	"syscall"
)

// fileDeviceAndInode 返回路径（跟随符号链接）所在文件系统的 device 与 inode。
func fileDeviceAndInode(path string) (uint64, uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("当前平台无法读取 device/inode")
	}
	return uint64(stat.Dev), uint64(stat.Ino), nil
}
