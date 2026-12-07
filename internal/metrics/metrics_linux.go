//go:build linux

package metrics

import (
	"os"
	"path/filepath"
	"strings"
)

// readRaw Linux：/proc/self/stat、statm、/proc/stat、meminfo、diskstats、mounts。
func readRaw() (raw, error) {
	var r raw
	if b, err := os.ReadFile("/proc/self/stat"); err == nil {
		r.procSec, r.procOK = procCPUSec(string(b))
	}
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		if p, ok := rssPages(string(b)); ok {
			r.rss = p * int64(os.Getpagesize())
		}
	}
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		if idle, total, ok := sysTimes(strings.SplitN(string(b), "\n", 2)[0]); ok {
			r.sysIdle, r.sysTotal, r.sysOK = idle, total, true
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		if total, avail, ok := meminfo(string(b)); ok {
			r.memTotal, r.memUsed = total, total-avail
		}
	}
	if b, err := os.ReadFile("/proc/diskstats"); err == nil {
		r.disks = diskstats(string(b))
	}
	if b, err := os.ReadFile("/proc/mounts"); err == nil {
		r.mounts = mounts(string(b))
	}
	return r, nil
}

// resolveDisks 目标目录 → 挂载设备 → diskstats 行（分区缺行时回退整盘）。
func resolveDisks(targets []Target, r raw) []diskSel {
	var out []diskSel
	seen := map[string]bool{}
	for _, t := range targets {
		dir := filepath.Clean(t.Dir)
		m, ok := matchMount(r.mounts, dir)
		if !ok {
			continue
		}
		name := strings.TrimPrefix(m.dev, "/dev/")
		if _, has := r.disks[name]; !has {
			name = parentDev(name)
		}
		key := name + "|" + t.Use
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, diskSel{dev: name, mount: m.point, use: t.Use})
	}
	return out
}