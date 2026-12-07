package metrics

import (
	"strconv"
	"strings"
)

// raw 一帧操作系统原始计数（平台层填充）。
type raw struct {
	procSec float64 // 进程 CPU 秒（user+system）
	procOK  bool
	rss     int64
	sysIdle float64 // 整机 idle 秒（含 iowait）
	sysTotal float64
	sysOK   bool
	memTotal int64
	memUsed  int64
	disks   map[string]diskRaw
	mounts  []mount
}

type diskRaw struct {
	ioTicksMs float64 // 忙碌毫秒（/proc/diskstats 第 13 列）
	rdSectors float64 // 读扇区（第 6 列，512B/扇区）
	wrSectors float64 // 写扇区（第 10 列）
}

type mount struct {
	dev    string
	point  string
	fstype string
}

// diskSel 目标目录解析出的盘。
type diskSel struct {
	dev   string
	mount string
	use   string
}

// procCPUSec 解析 /proc/self/stat 的 utime+stime（第 14/15 域，tick=100Hz）。
// comm 可能含空格与括号，故以最后一个 ")" 切分。
func procCPUSec(stat string) (float64, bool) {
	i := strings.LastIndex(stat, ")")
	if i < 0 || i+2 >= len(stat) {
		return 0, false
	}
	f := strings.Fields(stat[i+2:])
	if len(f) < 13 {
		return 0, false
	}
	u, e1 := strconv.ParseFloat(f[11], 64)
	s, e2 := strconv.ParseFloat(f[12], 64)
	if e1 != nil || e2 != nil {
		return 0, false
	}
	return (u + s) / 100, true
}

// rssPages 解析 /proc/self/statm 第 2 域（ resident 页数）。
func rssPages(statm string) (int64, bool) {
	f := strings.Fields(statm)
	if len(f) < 2 {
		return 0, false
	}
	n, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// sysTimes 解析 /proc/stat 首行 cpu 聚合：idle+iowait 与 total（前 8 域）。
func sysTimes(line string) (idle, total float64, ok bool) {
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return 0, 0, false
	}
	var vals [8]float64
	for i := 0; i < 8; i++ {
		v, err := strconv.ParseFloat(f[i+1], 64)
		if err != nil {
			return 0, 0, false
		}
		vals[i] = v
		total += v
	}
	return vals[3] + vals[4], total, true
}

// meminfo 解析 /proc/meminfo 的 MemTotal/MemAvailable（kB → 字节）。
func meminfo(content string) (total, avail int64, ok bool) {
	for _, ln := range strings.Split(content, "\n") {
		f := strings.Fields(ln)
		if len(f) < 2 {
			continue
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			avail = v * 1024
		}
	}
	return total, avail, total > 0
}

// diskstats 解析 /proc/diskstats → 设备名 → 计数。
func diskstats(content string) map[string]diskRaw {
	out := map[string]diskRaw{}
	for _, ln := range strings.Split(content, "\n") {
		f := strings.Fields(ln)
		if len(f) < 13 {
			continue
		}
		rd, e1 := strconv.ParseFloat(f[5], 64)
		wr, e2 := strconv.ParseFloat(f[9], 64)
		tk, e3 := strconv.ParseFloat(f[12], 64)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		out[f[2]] = diskRaw{ioTicksMs: tk, rdSectors: rd, wrSectors: wr}
	}
	return out
}

// mounts 解析 /proc/mounts（仅 /dev/ 下的真实块设备）。
func mounts(content string) []mount {
	var out []mount
	for _, ln := range strings.Split(content, "\n") {
		f := strings.Fields(ln)
		if len(f) < 3 || !strings.HasPrefix(f[0], "/dev/") {
			continue
		}
		out = append(out, mount{dev: f[0], point: f[1], fstype: f[2]})
	}
	return out
}

// matchMount 取覆盖 dir 的最长挂载点。
func matchMount(ms []mount, dir string) (mount, bool) {
	best := mount{}
	found := false
	for _, m := range ms {
		p := m.point
		if dir == p || strings.HasPrefix(dir, strings.TrimSuffix(p, "/")+"/") {
			if len(p) > len(best.point) {
				best, found = m, true
			}
		}
	}
	return best, found
}

// parentDev 分区名回退整盘名：nvme0n1p3→nvme0n1、sda1→sda；其余原样。
func parentDev(name string) string {
	if i := strings.LastIndex(name, "p"); i > 0 && allDigits(name[i+1:]) && strings.Contains(name[:i], "nvme") {
		return name[:i]
	}
	j := len(name)
	for j > 0 && name[j-1] >= '0' && name[j-1] <= '9' {
		j--
	}
	pre := name[:j]
	if j > 0 && j < len(name) && allLetters(pre) &&
		(strings.HasPrefix(pre, "sd") || strings.HasPrefix(pre, "hd") || strings.HasPrefix(pre, "vd") || strings.HasPrefix(pre, "xvd")) {
		return pre
	}
	return name
}

func allLetters(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}