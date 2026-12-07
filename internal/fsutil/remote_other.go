//go:build !linux

package fsutil

// 非 Linux 平台无 statfs f_type 语义：一律视为本地（与旧版 DevOf 恒 0、
// 跨设备检测自动失效的行为一致）。Windows 本地测试不受影响；fnOS（Linux）为唯一生产目标。
type RemoteFS struct{}

func (r *RemoteFS) IsRemote(path string, dev uint64) bool { return false }

func IsRemotePath(path string) bool { return false }