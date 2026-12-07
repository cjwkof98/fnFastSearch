package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestProcCPUSec(t *testing.T) {
	// comm 含空格与括号；state 占 f[0]，utime=f[11] stime=f[12] → 150+250 tick = 4.0s
	stat := "4321 (my proc) S " + strings.Join([]string{"0", "0", "0", "0", "0", "0", "0", "0", "0", "0", "150", "250", "0", "0", "0", "0", "0", "0", "0", "0"}, " ")
	sec, ok := procCPUSec(stat)
	if !ok || sec != 4.0 {
		t.Fatalf("procCPUSec=%v ok=%v want 4.0", sec, ok)
	}
	if _, ok := procCPUSec("garbage"); ok {
		t.Fatal("无括号应解析失败")
	}
}

func TestRssPages(t *testing.T) {
	n, ok := rssPages("1234 567 89 10 0 20 0")
	if !ok || n != 567 {
		t.Fatalf("rssPages=%v ok=%v", n, ok)
	}
}

func TestSysTimes(t *testing.T) {
	idle, total, ok := sysTimes("cpu  100 0 50 800 20 0 10 0 0 0")
	if !ok || idle != 820 || total != 980 {
		t.Fatalf("idle=%v total=%v ok=%v", idle, total, ok)
	}
	if _, _, ok := sysTimes("cpu 1 2"); ok {
		t.Fatal("域不足应失败")
	}
}

func TestMeminfo(t *testing.T) {
	total, avail, ok := meminfo("MemTotal:       16384000 kB\nMemFree:  100 kB\nMemAvailable:   8192000 kB\n")
	if !ok || total != 16384000*1024 || avail != 8192000*1024 {
		t.Fatalf("total=%v avail=%v ok=%v", total, avail, ok)
	}
}

func TestDiskstats(t *testing.T) {
	m := diskstats(" 8 0 sda 100 0 2000 50 60 0 4000 70 0 900 1200\n 259 0 nvme0n1p3 1 0 10 1 1 0 20 1 0 30 40\n")
	d, ok := m["sda"]
	if !ok || d.rdSectors != 2000 || d.wrSectors != 4000 || d.ioTicksMs != 900 {
		t.Fatalf("sda=%+v ok=%v", d, ok)
	}
	if _, ok := m["nvme0n1p3"]; !ok {
		t.Fatal("nvme 分区行应解析")
	}
}

func TestMountsAndMatch(t *testing.T) {
	ms := mounts("/dev/sda1 /vol1 ext4 rw 0 0\ntmpfs /run tmpfs rw 0 0\n/dev/nvme0n1p3 / ext4 rw 0 0\n")
	if len(ms) != 2 {
		t.Fatalf("应过滤 tmpfs，got %d", len(ms))
	}
	m, ok := matchMount(ms, "/vol1/1000/docs")
	if !ok || m.point != "/vol1" {
		t.Fatalf("match=%+v ok=%v", m, ok)
	}
	m, ok = matchMount(ms, "/")
	if !ok || m.point != "/" {
		t.Fatalf("root match=%+v ok=%v", m, ok)
	}
	// 无根挂载时 /vol1x 不应命中 /vol1
	ms2 := mounts("/dev/sda1 /vol1 ext4 rw 0 0\n")
	if _, ok := matchMount(ms2, "/vol1x/data"); ok {
		t.Fatal("无根挂载时 /vol1x 不应命中 /vol1")
	}
	if m, ok := matchMount(ms, "/vol1x/data"); !ok || m.point != "/" {
		t.Fatal("根挂载应覆盖任意路径")
	}
}

func TestParentDev(t *testing.T) {
	cases := map[string]string{
		"nvme0n1p3": "nvme0n1",
		"sda1":      "sda",
		"nvme0n1":   "nvme0n1",
		"dm-0":      "dm-0",
		"md0":       "md0",
		"vdb2":      "vdb",
	}
	for in, want := range cases {
		if got := parentDev(in); got != want {
			t.Errorf("parentDev(%s)=%s want %s", in, got, want)
		}
	}
}

// 采样器机制：按需启动/立即停止/快照与趋势（平台 readRaw 真实调用）。
func TestSamplerLifecycle(t *testing.T) {
	s := NewSampler(func() []Target { return nil }, func() Index { return Index{CommitMs: 3} })
	if s.View().Running {
		t.Fatal("未 Ensure 不应在采样")
	}
	s.Ensure(1000)
	if !s.View().Running {
		t.Fatal("Ensure 后应在采样")
	}
	s.sampleOnce()
	time.Sleep(350 * time.Millisecond)
	s.sampleOnce()
	v := s.View()
	if v.Sample == nil {
		t.Fatal("应有采样帧")
	}
	if v.Sample.ProcCPU < 0 {
		t.Fatalf("第二帧进程 CPU 应可得，got %v", v.Sample.ProcCPU)
	}
	if len(v.Hist.RSS) < 2 {
		t.Fatalf("RSS 趋势应≥2 点，got %d", len(v.Hist.RSS))
	}
	if v.Index.CommitMs != 3 {
		t.Fatal("Index 注入应透传")
	}
	s.Stop()
	if s.View().Running {
		t.Fatal("Stop 后应停止")
	}
	s.Stop() // 幂等
}