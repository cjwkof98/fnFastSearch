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
// 约定：-roots auto（默认）时走 DeriveFnOSRoots 自动推导 fnOS 用户目录；
// -db 留空时优先 $TRM_PKGVAR（fnOS 应用框架注入），其次当前目录。
func FromArgs(args []string) (*Config, error) {
	fs := flag.NewFlagSet("fnsearch", flag.ContinueOnError)
	db := fs.String("db", "", "SQLite 库路径（默认 $TRM_PKGVAR/fnsearch.db 或 ./fnsearch.db）")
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
		c.Roots = DeriveFnOSRoots("/")
	} else {
		c.Roots = splitList(*roots)
	}
	if len(c.Roots) == 0 {
		return nil, fmt.Errorf("未找到可索引目录；请用 -roots 显式指定（逗号分隔绝对路径）")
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
	} else if pv := strings.TrimSpace(os.Getenv("TRM_PKGVAR")); pv != "" {
		c.DB = filepath.Join(pv, "fnsearch.db")
	} else {
		c.DB = "fnsearch.db"
	}
	return c, nil
}

// DeriveFnOSRoots 探测 fnOS 用户空间：
// base 下所有 vol* 挂载卷中，名字以数字开头的子目录（如 /vol1/1000、
// /vol02/1000-1-xxx）即各用户/团队目录；@ 开头的系统目录天然不入选。
// 云盘/网络挂载（fnOS cloud-storage 等 fuse 挂载点，dev 与所在卷不同）默认排除。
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
		volDev, _ := fsutil.DevOf(volPath)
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
			if dev, err := fsutil.DevOf(p); err == nil && dev != 0 && volDev != 0 && dev != volDev {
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
