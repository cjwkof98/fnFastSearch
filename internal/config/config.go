package config

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"fnsearch/internal/fsutil"
)

// Config 运行配置。除 roots 复杂场景外均有默认值（默认设置即最优）。
type Config struct {
	DB          string
	Sock        string // unix socket（fnOS 网关入口），空则不监听
	Roots       []string
	Exclude     []string
	Addr        string
	ReconcileAt string
}

// DefaultExclude fnOS 环境默认排除（按 basename 匹配，见 scanner 排除规则第三节）。
var DefaultExclude = []string{
	".@#local", "lost+found", "@appcenter", "@appdata", "@appconf",
	"@appmeta", "@apphome", "@apptemp", "@recycle",
}

// FromArgs 解析命令行。非法用法返回 error（含提示）。
// 约定：-roots auto（默认）时优先用 fnOS 用户授权目录（TRIM_DATA_ACCESSIBLE_PATHS），
// 未授权则回退到 DeriveFnOSRoots 自动推导 fnOS 用户目录；
// -db 留空时优先 $TRIM_PKGVAR（fnOS 应用框架注入），其次当前目录。
func FromArgs(args []string) (*Config, error) {
	fs := flag.NewFlagSet("fnsearch", flag.ContinueOnError)
	db := fs.String("db", "", "SQLite 库路径（默认 $TRIM_PKGVAR/fnsearch.db 或 ./fnsearch.db）")
	roots := fs.String("roots", "auto", "索引根目录（逗号分隔绝对路径）；auto 自动探测 fnOS 用户空间")
	exclude := fs.String("exclude", strings.Join(DefaultExclude, ","), "排除规则（逗号分隔）：以*结尾为前缀、含分隔符为 glob、否则按文件名匹配")
	addr := fs.String("addr", "127.0.0.1:18099", "TCP 监听地址（留空则不监听 TCP）")
	sock := fs.String("sock", "", "unix socket 监听路径（fnOS 网关入口）")
	at := fs.String("reconcile", "04:30", "每日对账时刻 hh:mm")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	c := &Config{
		Sock:        *sock,
		Addr:        *addr,
		ReconcileAt: *at,
	}

	// 根目录
	if strings.TrimSpace(*roots) == "auto" {
		c.Roots = AuthorizedRoots()
		if len(c.Roots) == 0 {
			c.Roots = DeriveFnOSRoots("/")
		}
	} else {
		c.Roots = splitList(*roots)
	}
	if len(c.Roots) == 0 {
		// v1.4.1：不再致命退出——服务照常启动（可安装可打开），
		// 前端展示「待授权目录」引导；对账在空 roots 时跳过 diff，不会清空已有索引。
		log.Printf("[roots] 警告：未找到可索引目录（fnOS 未授权且自动推导为空）；请在应用设置中授权目录后重启，或用 -roots 显式指定")
	}
	for _, r := range c.Roots {
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("根目录需用绝对路径：%q", r)
		}
	}

	c.Exclude = splitList(*exclude)

	// 库路径：框架数据目录优先
	if strings.TrimSpace(*db) != "" {
		c.DB = *db
	} else if pv := pkgVarDir(); pv != "" {
		c.DB = filepath.Join(pv, "fnsearch.db")
	} else {
		c.DB = "fnsearch.db"
	}
	return c, nil
}

// pkgVarDir fnOS 应用数据目录（官方变量 TRIM_PKGVAR；兼容旧拼写 TRM_PKGVAR）。
func pkgVarDir() string {
	for _, k := range []string{"TRIM_PKGVAR", "TRM_PKGVAR"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// AuthorizedRoots fnOS 用户在应用设置中授权的目录（TRIM_DATA_ACCESSIBLE_PATHS，冒号分隔）。
// 只保留存在的目录，避免把授权文件当扫描根；未授权时返回空，由调用方回退。
func AuthorizedRoots() []string {
	raw := strings.TrimSpace(os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(raw, ":") {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	if len(out) > 0 {
		log.Printf("[roots] 使用 fnOS 授权目录 %d 个", len(out))
	}
	return out
}

// DeriveFnOSRoots 探测 fnOS 用户空间：
// base 下所有 vol* 挂载卷中，名字以数字开头的子目录（如 /vol1/1000、
// /vol02/1000-1-xxx）即各用户/团队目录；@ 开头的系统目录天然不入选。
// 云盘/网络挂载按文件系统类型排除（v1.4.1：fnOS 用户目录是 btrfs 子卷，
// st_dev 与父卷不同但同属本地盘，旧 dev 比较会误杀全部用户目录）。
func DeriveFnOSRoots(base string) []string {
	var roots []string
	vols, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	for _, v := range vols {
		if !v.IsDir() || !strings.HasPrefix(v.Name(), "vol") {
			continue
		}
		volPath := filepath.Join(base, v.Name())
		sub, err := os.ReadDir(volPath)
		if err != nil {
			continue
		}
		for _, d := range sub {
			if !d.IsDir() {
				continue
			}
			if !isUserDirName(d.Name()) {
				continue
			}
			p := filepath.Join(volPath, d.Name())
			if fsutil.IsRemotePath(p) {
				log.Printf("[roots] 跳过挂载点（云盘/网络盘）：%s", p)
				continue
			}
			roots = append(roots, p)
		}
	}
	return roots
}

// isUserDirName 首字符为数字即视为用户目录（fnOS uid 命名，含 "1000-1-hash" 团队目录形态）。
func isUserDirName(name string) bool {
	if name == "" {
		return false
	}
	r := rune(name[0])
	return r >= '0' && r <= '9'
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
