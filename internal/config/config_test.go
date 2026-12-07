package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestDeriveFnOSRoots 用户目录选取：vol* 卷下数字开头目录入选；
// @ 系统目录、非 vol 卷、文件不入选。
// v0.4.1 回归：本地目录（含 btrfs 子卷形态命名）不得因设备号差异被跳过。
func TestDeriveFnOSRoots(t *testing.T) {
	base := t.TempDir()
	mkdir(t, filepath.Join(base, "vol1", "1000"))
	mkdir(t, filepath.Join(base, "vol1", "1000-1-8494e1a2")) // 团队目录（子卷形态）
	mkdir(t, filepath.Join(base, "vol1", "@appdata"))
	mkdir(t, filepath.Join(base, "vol02", "2000"))
	mkdir(t, filepath.Join(base, "notvol", "1000"))
	if err := os.WriteFile(filepath.Join(base, "vol1", "3000file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	got := DeriveFnOSRoots(base)
	want := []string{
		filepath.Join(base, "vol1", "1000"),
		filepath.Join(base, "vol1", "1000-1-8494e1a2"),
		filepath.Join(base, "vol02", "2000"),
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("根推导不符:\n期望 %v\n实际 %v", want, got)
	}

	if DeriveFnOSRoots(filepath.Join(base, "no-such")) != nil {
		t.Errorf("base 不存在应返回空")
	}
}

// TestFromArgsAutoEmptyNotFatal v0.4.1 核心回归：auto 推导为空不再返回 error，
// 服务可启动（前端引导授权）。用空授权 + 无 vol* 的临时 base 无法注入，
// 故仅断言「auto 不报错」这一行为契约（推导结果依机器环境而定）。
func TestFromArgsAutoEmptyNotFatal(t *testing.T) {
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
	c, err := FromArgs([]string{"-roots", "auto"})
	if err != nil {
		t.Fatalf("auto 不应致命退出: %v", err)
	}
	if c == nil {
		t.Fatal("配置为空")
	}
}

// TestFromArgsExplicitRoots 显式 roots：绝对路径通过；相对路径报错（口径不变）。
func TestFromArgsExplicitRoots(t *testing.T) {
	abs := t.TempDir()
	c, err := FromArgs([]string{"-roots", abs})
	if err != nil {
		t.Fatalf("绝对路径应通过: %v", err)
	}
	if len(c.Roots) != 1 || c.Roots[0] != abs {
		t.Errorf("roots 解析异常: %v", c.Roots)
	}
	if _, err := FromArgs([]string{"-roots", "relative/dir"}); err == nil {
		t.Errorf("相对路径应报错")
	}
}

// TestAuthorizedRootsEmpty 未授权（环境变量为空）返回空，由调用方回退推导。
func TestAuthorizedRootsEmpty(t *testing.T) {
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
	if got := AuthorizedRoots(); len(got) != 0 {
		t.Errorf("未授权应返回空: %v", got)
	}
}
