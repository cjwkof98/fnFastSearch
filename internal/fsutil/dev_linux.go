//go:build linux

// Package fsutil 提供跨设备（挂载点）检测：st_dev 变化即视为进入另一文件系统。
// 用于跳过云盘/fuse/网络挂载（fnOS 的 cloud-storage、NFS、CIFS 等）。
package fsutil

import (
	"fmt"
	"io/fs"
	"syscall"
)

// DevOf 返回路径所在文件系统的设备号。
func DevOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	return uint64(st.Dev), nil
}

// InfoDev 从 FileInfo 提取设备号（d.Info() 结果，省去二次 stat）。
func InfoDev(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
