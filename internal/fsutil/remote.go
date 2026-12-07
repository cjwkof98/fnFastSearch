// Package fsutil 远端文件系统判定（跨平台共享的 magic 表）。
//
// v1.4.1 起以「文件系统类型」（statfs f_type）判定云盘/网络挂载，替代 st_dev 比较：
// fnOS 使用 Btrfs，用户/团队目录（/vol*/1000*）是 btrfs 子卷，子卷的 st_dev
// 与父卷不同但物理上同一块盘——旧判据会把全部用户目录误判为网络盘，
// 导致 roots 推导为空、服务无法启动（真机故障）。
package fsutil

// 远端/云盘文件系统 magic（linux/magic.h）。命中即跳过，防网络 IO 拖垮扫描与监听。
const (
	magicNFS   = 0x6969     // NFS
	magicCIFS  = 0xFF534D42 // CIFS
	magicSMB2  = 0xFE534D42 // SMB2/3
	magicSMB   = 0x517B     // 旧 smbfs
	magicFUSE  = 0x65735546 // FUSE（fnOS cloud-storage 等云盘挂载）
	magic9P    = 0x01021997 // Plan 9 / virtio-9p
	magicAFS   = 0x5346414F // AFS
	magicCODA  = 0x73757245 // Coda
	magicNCP   = 0x564C     // Novell NetWare
	magicCeph  = 0x00C36400 // Ceph
)

// isRemoteType 判定 f_type 是否为远端/云盘文件系统。
// 本地类型（btrfs 0x9123683E、ext4 0xEF53、xfs 0x58465342、tmpfs、overlay 等）一律放行。
func isRemoteType(t int64) bool {
	switch t {
	case magicNFS, magicCIFS, magicSMB2, magicSMB, magicFUSE,
		magic9P, magicAFS, magicCODA, magicNCP, magicCeph:
		return true
	}
	return false
}