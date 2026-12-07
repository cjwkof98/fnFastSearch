//go:build linux

// Package fsutil 设备号工具：DevOf/InfoDev 提取 st_dev，供 RemoteFS 按 dev 缓存
// 文件系统类型（见 remote.go）。v1.4.1 起不再以 st_dev 变化判定挂载点——
// btrfs 子卷的 st_dev 与父卷不同但同属本地盘，旧判据会误杀 fnOS 用户目录。
package fsutil

import (
	"fmt"
	"io/fs"
	"syscall"
)

// DevOf 返回路径所在文件系统的设备号（兼作路径可读性检查）。
func DevOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	return uint64(st.Dev), nil
}

// InfoDev 从 FileInfo 提取设备号（d.Info() 结果，省去二次 stat），用作 RemoteFS 缓存键。
func InfoDev(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
