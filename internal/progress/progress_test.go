package progress

import (
	"testing"
	"time"
)

func TestBeginMutualExclusion(t *testing.T) {
	tr := New()
	if !tr.Begin("startup") {
		t.Fatal("空闲应可 Begin")
	}
	if tr.Begin("manual-full") {
		t.Fatal("扫描中应互斥")
	}
	if v := tr.Snapshot(); v.State != "scanning" || v.Mode != "startup" {
		t.Fatalf("快照状态错: %+v", v)
	}
	tr.End("startup", 3*time.Second, 100, 100, 0, 0, true)
	if !tr.Begin("manual-full") {
		t.Fatal("End 后应可再 Begin")
	}
	tr.End("manual-full", time.Second, 100, 1, 2, 3, true)
}

func TestHistoryOrderAndCap(t *testing.T) {
	tr := New()
	for i := 0; i < 10; i++ {
		if !tr.Begin("m") {
			t.Fatal("Begin 失败")
		}
		tr.End("m", time.Second, i, 0, 0, 0, true)
	}
	v := tr.Snapshot()
	if len(v.History) != 8 {
		t.Fatalf("历史应截断为 8 条: %d", len(v.History))
	}
	if v.History[0].Scanned != 9 || v.History[7].Scanned != 2 {
		t.Fatalf("历史应新→旧: %+v", v.History)
	}
}

func TestProgressAndSpeed(t *testing.T) {
	tr := New()
	tr.Begin("scheduled")
	tr.SetProgress(1000, 50, "/vol1/a")
	time.Sleep(1100 * time.Millisecond)
	v := tr.Snapshot()
	if v.ScannedFiles != 1000 || v.ScannedDirs != 50 || v.CurrentPath != "/vol1/a" {
		t.Fatalf("进度快照错: %+v", v)
	}
	if v.Speed <= 0 || v.Speed > 1000 {
		t.Fatalf("速度估算错: %d", v.Speed)
	}
	if v.ElapsedSeconds < 1 {
		t.Fatalf("耗时应 ≥1s: %d", v.ElapsedSeconds)
	}
	tr.End("scheduled", time.Second, 1000, 0, 0, 0, true)
	if v := tr.Snapshot(); v.State != "idle" || v.ScannedFiles != 0 {
		t.Fatalf("idle 快照应清零进度: %+v", v)
	}
}

func TestEventsAndLastIndex(t *testing.T) {
	tr := New()
	if tr.LastIndex() != 0 {
		t.Fatal("初始 lastIndex 应为 0")
	}
	tr.TouchIndex()
	if tr.LastIndex() == 0 {
		t.Fatal("TouchIndex 应刷新")
	}
	for i := 0; i < 5; i++ {
		tr.Event()
	}
	if v := tr.Snapshot(); v.EventsToday != 5 {
		t.Fatalf("事件计数错: %d", v.EventsToday)
	}
}