//go:build !unix

package singletenant

import (
	"os"
)

// fileDeviceAndInode 在非 Unix 平台不可用：返回零值，挂载身份核对按可用字段退化。
func fileDeviceAndInode(path string) (uint64, uint64, error) {
	if _, err := os.Stat(path); err != nil {
		return 0, 0, err
	}
	return 0, 0, nil
}
