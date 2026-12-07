// Package metrics 按需资源采样：仅在设置「性能监控」页打开期间采集，
// 关闭即停（显式 stop + 租约兜底），平时零开销。
// 口径：进程 CPU 占整机百分比；磁盘繁忙 = io 忙碌时间占比（Linux /proc/diskstats）。
// Windows 开发机提供进程/整机 CPU 与内存，磁盘繁忙不可得（nil → 前端显示 —）。
package metrics

import (
	"log"
	"runtime"
	"sync"
	"time"
)

// Target 一个需要观察磁盘的目录（索引库目录 / 扫描根）。
type Target struct {
	Dir string
	Use string // 用途说明，如「索引库」「扫描根」
}

// Index 索引侧开销指标，由 main 注入（避免 metrics 依赖 progress/store）。
type Index struct {
	QueueBatches int     `json:"queueBatches"` // 落库通道积压批次
	CommitMs     float64 `json:"commitMs"`     // 最近一次落库提交延迟
	DBBytes      int64   `json:"dbBytes"`      // 含 WAL/SHM
	ScanSpeed    int64   `json:"scanSpeed"`    // 文件/秒，空闲 0
	Scanning     bool    `json:"scanning"`
}

// Disk 单块物理盘的繁忙与吞吐。指针 nil = 当前平台/首帧不可得。
type Disk struct {
	Dev     string   `json:"dev"`
	Mount   string   `json:"mount"`
	Use     string   `json:"use"`
	BusyPct *float64 `json:"busyPct"`
	ReadBps *float64 `json:"readBps"`
	WrBps   *float64 `json:"writeBps"`
}

// Sample 一帧采样。CPU 为 -1 表示首帧/间隔异常不可得。
type Sample struct {
	At       time.Time `json:"at"`
	ProcCPU  float64   `json:"procCpuPct"`
	ProcRSS  int64     `json:"procRssBytes"`
	SysCPU   float64   `json:"sysCpuPct"`
	MemTotal int64     `json:"memTotal"`
	MemUsed  int64     `json:"memUsed"`
	Disks    []Disk    `json:"disks"`
}

// Hist 趋势环缓冲（各序列独立追加，-1 不入列；前端按各自长度右对齐绘制）。
type Hist struct {
	CPUProc []float64 `json:"cpuProc"`
	CPUSys  []float64 `json:"cpuSys"`
	RSS     []float64 `json:"rss"`
	Busy    []float64 `json:"busy"`
}

// View /api/metrics 响应。
type View struct {
	Running bool    `json:"running"`
	Sample  *Sample `json:"sample"`
	Hist    Hist    `json:"hist"`
	Index   Index   `json:"index"`
}

const histCap = 60

// Sampler 按需采样器：Ensure 启动（前端轮询期间），Stop 立即停；
// 租约 = 2×轮询间隔+2s，超期无请求自动停（防浏览器崩溃漏停）。
type Sampler struct {
	mu      sync.Mutex
	running bool
	stop    chan struct{}
	lastHit time.Time
	lease   time.Duration
	iv      time.Duration

	prev   *raw
	prevAt time.Time
	latest *Sample
	hist   Hist

	targets func() []Target
	index   func() Index
}

func NewSampler(targets func() []Target, index func() Index) *Sampler {
	return &Sampler{targets: targets, index: index, iv: 2 * time.Second}
}

// Ensure 记录一次前端心跳并按需启动采样循环。intervalMs 为前端轮询间隔。
func (s *Sampler) Ensure(intervalMs int) {
	if intervalMs < 500 {
		intervalMs = 500
	}
	if intervalMs > 10000 {
		intervalMs = 10000
	}
	iv := time.Duration(intervalMs) * time.Millisecond
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastHit = time.Now()
	s.iv = iv
	s.lease = 2*iv + 2*time.Second
	if !s.running {
		s.running = true
		s.stop = make(chan struct{})
		go s.loop(s.stop)
		log.Printf("[metrics] 采样启动（间隔 %s，租约 %s）", iv, s.lease)
	}
}

// Stop 立即停止采样（前端离开性能页/关闭设置时调用）。
func (s *Sampler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		s.running = false
		close(s.stop)
		log.Printf("[metrics] 采样停止（设置已关闭或离开性能页）")
	}
}

func (s *Sampler) loop(stop chan struct{}) {
	for {
		s.mu.Lock()
		iv := s.iv
		expired := time.Since(s.lastHit) > s.lease
		s.mu.Unlock()
		if expired {
			s.Stop()
			return
		}
		s.sampleOnce()
		select {
		case <-stop:
			return
		case <-time.After(iv):
		}
	}
}

func (s *Sampler) sampleOnce() {
	r, err := readRaw()
	if err != nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	prev, prevAt := s.prev, s.prevAt
	s.mu.Unlock()

	dt := now.Sub(prevAt).Seconds()
	valid := prev != nil && dt > 0.2 && dt < 30 // 首帧或长间隔：只立基线，不出速率
	sm := Sample{At: now, ProcCPU: -1, SysCPU: -1, ProcRSS: r.rss, MemTotal: r.memTotal, MemUsed: r.memUsed}
	if valid && r.procOK && prev.procOK {
		sm.ProcCPU = clamp((r.procSec-prev.procSec)/dt/float64(runtime.NumCPU())*100, 0, 100)
	}
	if valid && r.sysOK && prev.sysOK {
		if dTot := r.sysTotal - prev.sysTotal; dTot > 0 {
			sm.SysCPU = clamp((1-(r.sysIdle-prev.sysIdle)/dTot)*100, 0, 100)
		}
	}
	sels := resolveDisks(s.targets(), r)
	prevDisks := map[string]diskRaw{}
	if prev != nil {
		prevDisks = prev.disks
	}
	var busyMax float64 = -1
	for _, sel := range sels {
		d := Disk{Dev: sel.dev, Mount: sel.mount, Use: sel.use}
		cur, ok1 := r.disks[sel.dev]
		old, ok2 := prevDisks[sel.dev]
		if valid && ok1 && ok2 {
			busy := clamp((cur.ioTicksMs-old.ioTicksMs)/(dt*1000)*100, 0, 100)
			rd := (cur.rdSectors - old.rdSectors) * 512 / dt
			wr := (cur.wrSectors - old.wrSectors) * 512 / dt
			if rd < 0 {
				rd = 0
			}
			if wr < 0 {
				wr = 0
			}
			d.BusyPct, d.ReadBps, d.WrBps = &busy, &rd, &wr
			if busy > busyMax {
				busyMax = busy
			}
		}
		sm.Disks = append(sm.Disks, d)
	}

	s.mu.Lock()
	s.prev, s.prevAt = &r, now
	s.latest = &sm
	push := func(arr *[]float64, v float64) {
		if v < 0 {
			return
		}
		*arr = append(*arr, v)
		if len(*arr) > histCap {
			*arr = (*arr)[1:]
		}
	}
	push(&s.hist.CPUProc, sm.ProcCPU)
	push(&s.hist.CPUSys, sm.SysCPU)
	push(&s.hist.RSS, float64(sm.ProcRSS)/1048576)
	push(&s.hist.Busy, busyMax)
	s.mu.Unlock()
}

// View 当前快照 + 趋势 + 索引开销（不触发采样）。
func (s *Sampler) View() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Running: s.running, Hist: Hist{
		CPUProc: append([]float64(nil), s.hist.CPUProc...),
		CPUSys:  append([]float64(nil), s.hist.CPUSys...),
		RSS:     append([]float64(nil), s.hist.RSS...),
		Busy:    append([]float64(nil), s.hist.Busy...),
	}}
	if s.latest != nil {
		cp := *s.latest
		cp.Disks = append([]Disk(nil), s.latest.Disks...)
		v.Sample = &cp
	}
	if s.index != nil {
		v.Index = s.index()
	}
	return v
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}