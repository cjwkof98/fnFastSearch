//go:build !linux

// Package fsutil：非 Linux 平台暂无设备号语义（返回 0），dev 缓存键恒 0 不生效。
// Windows 本地测试不受影响；fnOS（Linux）为唯一生产目标。
package fsutil

import "io/fs"

func DevOf(path string) (uint64, error) { return 0, nil }

func InfoDev(fi fs.FileInfo) uint64 { return 0 }
