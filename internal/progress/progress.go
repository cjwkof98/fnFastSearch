// Package progress 索引运行状态跟踪：扫描进度、实时事件计数、
// 最近索引写入时间、扫描历史。供 /api/progress 与 /api/stats 消费。
// 内存态（历史不跨重启持久化；设置与索引本身在 SQLite）。
package progress

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Record 一次扫描的历史记录。
type Record struct {
	At       time.Time     `json:"at"`
	Mode     string        `json:"mode"` // startup/scheduled/manual-full/manual-reconcile/exclude-cleanup
	Duration time.Duration `json:"-"`
	Seconds  int           `json:"seconds"`
	Scanned  int           `json:"scanned"`
	Added    int           `json:"added"`
	Removed  int           `json:"removed"`
	Changed  int           `json:"changed"`
	Ok       bool          `json:"ok"`
}

// View /api/progress 快照。
type View struct {
	State          string   `json:"state"` // idle / scanning
	Mode           string   `json:"mode"`
	StartedAt      int64    `json:"startedAt"` // unix 秒，0=未在扫
	ElapsedSeconds int      `json:"elapsedSeconds"`
	ScannedFiles   int64    `json:"scannedFiles"`
	ScannedDirs    int64    `json:"scannedDirs"`
	CurrentPath    string   `json:"currentPath"`
	Speed          int64    `json:"speed"` // 文件/秒
	EventsToday    int64    `json:"eventsToday"`
	LastIndexAt    int64    `json:"lastIndexAt"` // unix 秒，索引库最后一次写入
	History        []Record `json:"history"`     // 新→旧，最多 8 条
}

// Tracker 并发安全的状态跟踪器。同一时刻只允许一个扫描（Begin 互斥）。
type Tracker struct {
	mu      sync.Mutex
	state   string
	mode    string
	started time.Time
	files   int64
	dirs    int64
	cur     string
	evDay   string
	evCount int64
	hist    []Record

	lastIdx atomic.Int64
	commitBits atomic.Uint64
}

func New() *Tracker { return &Tracker{state: "idle"} }

// Begin 尝试进入扫描态；已有扫描在跑时返回 false（调用方据此回 409/跳过）。
func (t *Tracker) Begin(mode string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state != "idle" {
		return false
	}
	t.state = "scanning"
	t.mode = mode
	t.started = time.Now()
	t.files, t.dirs, t.cur = 0, 0, ""
	return true
}

// SetProgress 扫描遍历回调（scanner 每批上报）。
func (t *Tracker) SetProgress(files, dirs int64, cur string) {
	t.mu.Lock()
	t.files, t.dirs, t.cur = files, dirs, cur
	t.mu.Unlock()
}

// End 扫描收尾：回到 idle 并记一条历史。
func (t *Tracker) End(mode string, dur time.Duration, scanned, added, removed, changed int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state = "idle"
	t.mode = ""
	rec := Record{
		At: time.Now(), Mode: mode, Duration: dur,
		Seconds: int(dur.Round(time.Second) / time.Second),
		Scanned: scanned, Added: added, Removed: removed, Changed: changed, Ok: ok,
	}
	t.hist = append([]Record{rec}, t.hist...)
	if len(t.hist) > 8 {
		t.hist = t.hist[:8]
	}
}

// TouchIndex 索引库一次写入落库成功后调用（实时增量批次或扫描落库）。
func (t *Tracker) TouchIndex() { t.lastIdx.Store(time.Now().Unix()) }

// SetCommit 记录最近一次落库批次的提交延迟（含 fsync），供性能监控展示。
func (t *Tracker) SetCommit(d time.Duration) {
	t.commitBits.Store(math.Float64bits(d.Seconds() * 1000))
}

// CommitMs 最近落库提交延迟（毫秒，0=尚未落库）。
func (t *Tracker) CommitMs() float64 { return math.Float64frombits(t.commitBits.Load()) }

// LastIndex 最近索引写入 unix 秒（0=启动后尚未写入）。
func (t *Tracker) LastIndex() int64 { return t.lastIdx.Load() }

// Event 实时增量通道处理一个事件时调用（按日计数）。
func (t *Tracker) Event() {
	day := time.Now().Format("2006-01-02")
	t.mu.Lock()
	if t.evDay != day {
		t.evDay, t.evCount = day, 0
	}
	t.evCount++
	t.mu.Unlock()
}

// Snapshot 当前状态快照（speed 按已扫文件/已耗时估算）。
func (t *Tracker) Snapshot() View {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := View{
		State:       t.state,
		Mode:        t.mode,
		EventsToday: t.evCount,
		LastIndexAt: t.lastIdx.Load(),
		History:     append([]Record(nil), t.hist...),
	}
	if t.evDay != time.Now().Format("2006-01-02") {
		v.EventsToday = 0
	}
	if t.state == "scanning" {
		el := time.Since(t.started)
		v.StartedAt = t.started.Unix()
		v.ElapsedSeconds = int(el / time.Second)
		v.ScannedFiles, v.ScannedDirs, v.CurrentPath = t.files, t.dirs, t.cur
		if el > time.Second {
			v.Speed = int64(float64(t.files) / el.Seconds())
		}
	}
	return v
}