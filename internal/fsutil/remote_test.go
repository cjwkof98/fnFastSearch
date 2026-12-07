package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

// TestIsRemoteType magic 分类表：本地放行、远端拦截。
// v0.4.1 核心回归：btrfs（fnOS 用户目录子卷）必须判为本地。
func TestIsRemoteType(t *testing.T) {
	local := []struct {
		name string
		t    int64
	}{
		{"btrfs", 0x9123683E},
		{"ext4", 0xEF53},
		{"xfs", 0x58465342},
		{"tmpfs", 0x01021994},
		{"overlay", 0x794C7630},
	}
	for _, c := range local {
		if isRemoteType(c.t) {
			t.Errorf("%s(0x%X) 应判为本地", c.name, c.t)
		}
	}
	remote := []struct {
		name string
		t    int64
	}{
		{"nfs", 0x6969},
		{"cifs", 0xFF534D42},
		{"smb2", 0xFE534D42},
		{"fuse", 0x65735546},
		{"9p", 0x01021997},
		{"ceph", 0x00C36400},
	}
	for _, c := range remote {
		if !isRemoteType(c.t) {
			t.Errorf("%s(0x%X) 应判为远端", c.name, c.t)
		}
	}
}

// TestRemoteFSLocalDir 真实本地目录（含子目录）必须放行；
// Linux 走 statfs 实测，非 Linux 走 no-op 桩，两平台结论一致。
func TestRemoteFSLocalDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "1000-1-abc") // 模拟 fnOS 团队目录命名
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	var r RemoteFS
	for _, p := range []string{root, sub} {
		if r.IsRemote(p, 0) {
			t.Errorf("本地目录被误判为远端：%s", p)
		}
		if r.IsRemote(p, 42) { // 带 dev 缓存键同样放行
			t.Errorf("本地目录被误判为远端（缓存路径）：%s", p)
		}
		if IsRemotePath(p) {
			t.Errorf("IsRemotePath 误判本地目录：%s", p)
		}
	}
	// 不存在的路径：statfs 失败 → 放行（宁可多扫，不误杀）
	if r.IsRemote(filepath.Join(root, "no-such-dir"), 0) {
		t.Errorf("不可判定路径应放行")
	}
}
