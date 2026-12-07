//go:build linux

package fsutil

import (
	"sync"
	"syscall"
)

// RemoteFS 按文件系统类型判定云盘/网络挂载，按 st_dev 缓存 f_type：
// 同一 st_dev 必属同一挂载，类型稳定；不同 dev（含 btrfs 子卷的匿名设备号）
// 首次 statfs 后入缓存，扫描/监听热路径每目录仅一次 map 查询。
// 零值可用；并发安全（sync.Map）。
type RemoteFS struct {
	cache sync.Map // st_dev(uint64) → f_type(int64)
}

// IsRemote 判定路径是否位于云盘/网络文件系统。
// dev 为该路径的 st_dev（InfoDev 取得，可为 0）；非 0 时按 dev 缓存避免重复 statfs。
// statfs 失败时放行（宁可多扫，不误杀本地目录）。
func (r *RemoteFS) IsRemote(path string, dev uint64) bool {
	if dev != 0 {
		if v, ok := r.cache.Load(dev); ok {
			return isRemoteType(v.(int64))
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false
	}
	t := int64(st.Type)
	if dev != 0 {
		r.cache.Store(dev, t)
	}
	return isRemoteType(t)
}

// IsRemotePath 一次性判定（根目录推导等少量调用场景，不走缓存）。
func IsRemotePath(path string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false
	}
	return isRemoteType(int64(st.Type))
}