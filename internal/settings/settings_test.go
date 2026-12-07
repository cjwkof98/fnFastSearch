package settings

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	sqlitestore "fnsearch/internal/store/sqlite"
)

func TestNextFireMatrix(t *testing.T) {
	// now = 2026-12-07 10:00:00 周一
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	cases := []struct {
		name string
		sc   Sched
		want time.Time
		ok   bool
	}{
		{"hourly 未到分", Sched{Enabled: true, Freq: "hourly", Minute: 30}, time.Date(2026, 12, 7, 10, 30, 0, 0, time.Local), true},
		{"hourly 已过整分", Sched{Enabled: true, Freq: "hourly", Minute: 0}, time.Date(2026, 12, 7, 11, 0, 0, 0, time.Local), true},
		{"daily 已过", Sched{Enabled: true, Freq: "daily", Time: "04:30"}, time.Date(2026, 12, 8, 4, 30, 0, 0, time.Local), true},
		{"daily 未到", Sched{Enabled: true, Freq: "daily", Time: "10:01"}, time.Date(2026, 12, 7, 10, 1, 0, 0, time.Local), true},
		{"daily 恰等于now", Sched{Enabled: true, Freq: "daily", Time: "10:00"}, time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local), true},
		{"weekly 周五", Sched{Enabled: true, Freq: "weekly", Weekday: 5, Time: "04:30"}, time.Date(2026, 12, 11, 4, 30, 0, 0, time.Local), true},
		{"weekly 本周一已过", Sched{Enabled: true, Freq: "weekly", Weekday: 1, Time: "04:30"}, time.Date(2026, 12, 14, 4, 30, 0, 0, time.Local), true},
		{"monthly 1日已过", Sched{Enabled: true, Freq: "monthly", Monthday: 1, Time: "04:30"}, time.Date(2027, 1, 1, 4, 30, 0, 0, time.Local), true},
		{"monthly 月末", Sched{Enabled: true, Freq: "monthly", Monthday: 0, Time: "04:30"}, time.Date(2026, 12, 31, 4, 30, 0, 0, time.Local), true},
		{"monthly 今日已过", Sched{Enabled: true, Freq: "monthly", Monthday: 7, Time: "04:30"}, time.Date(2027, 1, 7, 4, 30, 0, 0, time.Local), true},
		{"停用", Sched{Enabled: false, Freq: "daily", Time: "04:30"}, time.Time{}, false},
		{"非法频率", Sched{Enabled: true, Freq: "yearly", Time: "04:30"}, time.Time{}, false},
		{"非法时间", Sched{Enabled: true, Freq: "daily", Time: "25:00"}, time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := NextFire(c.sc, now)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: got %v ok=%v, want %v ok=%v", c.name, got, ok, c.want, c.ok)
		}
	}
	// 二月月末：2027-01-31 10:00 起，月末档 → 2027-02-28
	now2 := time.Date(2027, 1, 31, 10, 0, 0, 0, time.Local)
	got, ok := NextFire(Sched{Enabled: true, Freq: "monthly", Monthday: 0, Time: "04:30"}, now2)
	if !ok || !got.Equal(time.Date(2027, 2, 28, 4, 30, 0, 0, time.Local)) {
		t.Errorf("二月月末: got %v ok=%v", got, ok)
	}
}

func TestValidate(t *testing.T) {
	ok := Default()
	if err := ok.Validate(); err != nil {
		t.Fatalf("默认设置应合法: %v", err)
	}
	bad := []struct {
		name string
		mut  func(*Settings)
	}{
		{"频率非法", func(s *Settings) { s.Sched.Freq = "yearly" }},
		{"时间非法", func(s *Settings) { s.Sched.Time = "4:70" }},
		{"日期越界", func(s *Settings) { s.Sched.Monthday = 31 }},
		{"隐藏全部", func(s *Settings) { s.Types[0].On = false }},
		{"内置缺失", func(s *Settings) { s.Types = s.Types[1:] }},
		{"内置重复", func(s *Settings) { s.Types[1] = s.Types[2] }},
		{"自定义空规则", func(s *Settings) { s.Custom = []CustomFilter{{N: "x", Q: " "}} }},
		{"自定义重名", func(s *Settings) {
			s.Custom = []CustomFilter{{N: "x", Q: "ext:pdf"}, {N: "x", Q: "ext:jpg"}}
		}},
		{"排除重复", func(s *Settings) { s.Exclude = []string{"a", "a"} }},
	}
	for _, c := range bad {
		s := Default()
		c.mut(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: 应校验失败", c.name)
		}
	}
	// 合法自定义：排序/隐藏/改名/自定义项/排除
	good := Default()
	good.Types[1], good.Types[2] = good.Types[2], good.Types[1]
	good.Types[5].On = false
	good.Types[5].N = "声音"
	good.Custom = []CustomFilter{{N: "PDF", Q: "ext:pdf;docx"}, {N: "大文件", Q: "size:>1gb"}}
	good.Exclude = []string{"/vol1/1000/docker", "node_modules"}
	if err := good.Validate(); err != nil {
		t.Fatalf("合法修改被拒: %v", err)
	}
}

func TestLoadSaveRoundtrip(t *testing.T) {
	st := sqlitestore.New()
	if err := st.Open(filepath.Join(t.TempDir(), "t.db")); err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, found := Load(st); found {
		t.Fatal("空库不应有设置")
	}
	want := Default()
	want.Sched = Sched{Enabled: true, Freq: "weekly", Weekday: 5, Time: "03:15", Minute: 30, Monthday: 1}
	want.Custom = []CustomFilter{{N: "PDF", Q: "ext:pdf"}}
	want.Exclude = []string{"node_modules"}
	want.Types[5].On = false
	if err := Save(st, want); err != nil {
		t.Fatal(err)
	}
	got, found := Load(st)
	if !found {
		t.Fatal("保存后应能读回")
	}
	if got.Sched != want.Sched || len(got.Custom) != 1 || got.Custom[0].Q != "ext:pdf" ||
		len(got.Exclude) != 1 || got.Types[5].On {
		t.Fatalf("读回不一致: %+v", got)
	}
	// 损坏 JSON → 回退默认
	if err := st.SetMeta(MetaKey, "{bad"); err != nil {
		t.Fatal(err)
	}
	if _, found := Load(st); found {
		t.Fatal("损坏设置应回退默认")
	}
}

func TestInitialFromConfig(t *testing.T) {
	abs := t.TempDir()
	s := InitialFromConfig("05:45", []string{"@recycle", "node_modules", "/vol1/x/*"}, []string{abs, " " + abs + " ", abs})
	if s.Sched.Time != "05:45" || s.Sched.Freq != "daily" {
		t.Fatalf("调度初始值错: %+v", s.Sched)
	}
	if len(s.Exclude) != 2 || s.Exclude[0] != "node_modules" || s.Exclude[1] != "/vol1/x/*" {
		t.Fatalf("系统默认应被滤除: %v", s.Exclude)
	}
	if len(s.Roots) != 1 || s.Roots[0] != filepath.Clean(abs) {
		t.Fatalf("索引目录应预填并去重: %v", s.Roots)
	}
	// 非法 reconcile 时刻保持默认
	s2 := InitialFromConfig("bad", nil, nil)
	if s2.Sched.Time != "04:30" {
		t.Fatalf("非法时刻应回退 04:30: %s", s2.Sched.Time)
	}
}

// TestRootsValidate 索引目录校验：绝对路径、去重（Clean 后）、允许空列表。
func TestRootsValidate(t *testing.T) {
	abs := t.TempDir()
	s := Default()
	s.Roots = []string{abs}
	if err := s.Validate(); err != nil {
		t.Fatalf("合法目录被拒: %v", err)
	}
	s.Roots = []string{} // 空 = 暂停索引，合法
	if err := s.Validate(); err != nil {
		t.Fatalf("空列表应合法: %v", err)
	}
	s.Roots = []string{"relative/dir"}
	if err := s.Validate(); err == nil {
		t.Fatal("相对路径应被拒")
	}
	s.Roots = []string{abs, abs + string(filepath.Separator)}
	if err := s.Validate(); err == nil {
		t.Fatal("Clean 后重复应被拒")
	}
	s.Roots = []string{"  "}
	if err := s.Validate(); err == nil {
		t.Fatal("空白目录应被拒")
	}
}

// TestRootsMigrationSemantics v0.5 迁移：旧库 JSON 无 roots 键 → Load 后 Roots==nil
// （main 据此回填启动推导值）；用户主动清空 → 非 nil 空切片（不回填）。
func TestRootsMigrationSemantics(t *testing.T) {
	st := sqlitestore.New()
	if err := st.Open(filepath.Join(t.TempDir(), "t.db")); err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 构造旧版本 JSON：完整设置去掉 roots 键
	b, err := json.Marshal(Default())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "roots")
	old, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(MetaKey, string(old)); err != nil {
		t.Fatal(err)
	}
	got, found := Load(st)
	if !found {
		t.Fatal("旧库设置应可读")
	}
	if got.Roots != nil {
		t.Fatalf("无 roots 键应解为 nil（触发回填）: %v", got.Roots)
	}

	// 用户主动清空：roots:[] + roots_user_set:true → 非 nil 空切片且保留用户标记
	s := Default()
	s.Roots = []string{}
	s.RootsUserSet = true
	if err := Save(st, s); err != nil {
		t.Fatal(err)
	}
	got, found = Load(st)
	if !found || got.Roots == nil || len(got.Roots) != 0 || !got.RootsUserSet {
		t.Fatalf("主动清空应保留空切片和用户标记: found=%v roots=%v userSet=%v", found, got.Roots, got.RootsUserSet)
	}
}

func TestUnauthorizedFirstRunThenAuthorizedBackfill(t *testing.T) {
	st := sqlitestore.New()
	if err := st.Open(filepath.Join(t.TempDir(), "t.db")); err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 第一次启动没有任何授权目录：落库后必须仍是未初始化状态。
	initial := InitialFromConfig("04:30", nil, nil)
	if err := Save(st, initial); err != nil {
		t.Fatal(err)
	}
	got, found := Load(st)
	if !found || got.Roots != nil {
		t.Fatalf("未授权首启不应固化空列表: found=%v roots=%v", found, got.Roots)
	}

	// 授权后的重启：空库检测到授权目录，执行与 main 相同的回填与保存。
	authorized := []string{filepath.Join(t.TempDir(), "authorized")}
	if !ShouldBackfillRoots(got, authorized, 0) {
		t.Fatal("授权后应触发目录回填")
	}
	got.Roots = NormalizeRoots(authorized)
	if err := Save(st, got); err != nil {
		t.Fatal(err)
	}
	got, found = Load(st)
	if !found || len(got.Roots) != 1 || got.Roots[0] != authorized[0] {
		t.Fatalf("授权目录未正确回填: found=%v roots=%v", found, got.Roots)
	}
	if ShouldBackfillRoots(got, authorized, 0) {
		t.Fatal("已有目录不应重复回填")
	}
}

func TestInitialFromConfigEmptyRootsRemainsUninitialized(t *testing.T) {
	s := InitialFromConfig("04:30", nil, nil)
	if s.Roots != nil {
		t.Fatalf("未授权首启应保留 nil 以便授权后回填，实际=%v", s.Roots)
	}
	if s.RootsUserSet {
		t.Fatal("初始设置不应标记为用户主动修改")
	}
	root := filepath.Join(t.TempDir(), "root")
	s = InitialFromConfig("04:30", nil, []string{root})
	if len(s.Roots) != 1 || s.Roots[0] != root {
		t.Fatalf("已授权首启应预填目录，实际=%v", s.Roots)
	}
}

func TestShouldBackfillRoots(t *testing.T) {
	detected := []string{filepath.Join(t.TempDir(), "authorized")}
	tests := []struct {
		name    string
		roots   []string
		userSet bool
		indexed int64
		auto    []string
		want    bool
	}{
		{name: "旧库缺字段", roots: nil, indexed: 10, auto: detected, want: true},
		{name: "未授权首启的空库", roots: []string{}, auto: detected, want: true},
		{name: "已有索引不清空用户选择", roots: []string{}, indexed: 1, auto: detected, want: false},
		{name: "用户主动清空", roots: []string{}, userSet: true, auto: detected, want: false},
		{name: "已有目录", roots: detected, auto: detected, want: false},
		{name: "仍无授权目录", roots: nil, auto: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Default()
			s.Roots = tt.roots
			s.RootsUserSet = tt.userSet
			if got := ShouldBackfillRoots(s, tt.auto, tt.indexed); got != tt.want {
				t.Fatalf("ShouldBackfillRoots=%v，期望 %v", got, tt.want)
			}
		})
	}
}

func TestMergeExclude(t *testing.T) {
	m := MergeExclude([]string{"node_modules"})
	if len(m) < 10 || m[len(m)-1] != "node_modules" {
		t.Fatalf("合并排除表错: %v", m)
	}
}
