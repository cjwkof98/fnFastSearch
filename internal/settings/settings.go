// Package settings 运行时设置：持久化于索引库 meta 表（key="settings"，JSON），
// 保存即热生效（调度重算、排除更新、侧栏过滤），重启不丢失。
// 命令行参数仅作为首次启动（库中无设置时）的初始值来源。
package settings

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fnsearch/internal/config"
	"fnsearch/internal/query"
	"fnsearch/internal/store"
)

// MetaKey 设置在 meta 表中的键。
const MetaKey = "settings"

// Sched 全量扫描（diff 对账）调度。
// Freq: hourly/daily/weekly/monthly；Monthday=0 表示月末最后一天。
type Sched struct {
	Enabled  bool   `json:"enabled"`
	Freq     string `json:"freq"`
	Minute   int    `json:"minute"`   // hourly：每小时的第几分
	Time     string `json:"time"`     // daily/weekly/monthly：hh:mm
	Weekday  int    `json:"weekday"`  // 0=周日 … 6=周六
	Monthday int    `json:"monthday"` // 1..28，0=月末最后一天
}

// FilterItem 内置侧栏过滤项（k 为内置键，n 显示名，on 显示开关）。
type FilterItem struct {
	K  string `json:"k"`
	N  string `json:"n"`
	On bool   `json:"on"`
}

// CustomFilter 自定义过滤项：点击后把 Q 填入搜索框执行（Q 即搜索语法）。
type CustomFilter struct {
	N string `json:"n"`
	Q string `json:"q"`
}

// Settings 全部运行时设置。Exclude 仅含用户自定义规则，
// 系统默认排除（config.DefaultExclude）始终生效、不可删除。
// Roots 索引根目录（v0.5）：首次启动由启动推导/授权目录预填，用户可增删；
// nil = 尚未初始化（旧库缺字段，或首次启动时尚未授权），由 main 用启动推导值回填；
// [] = 空列表。RootsUserSet 区分用户主动清空与早期版本未授权首启误存的空列表。
type Settings struct {
	Sched   Sched          `json:"sched"`
	Types   []FilterItem   `json:"types"`
	Times   []FilterItem   `json:"times"`
	Custom  []CustomFilter `json:"custom"`
	Exclude []string       `json:"exclude"`
	Roots   []string       `json:"roots"`
	// RootsUserSet 仅在用户通过设置实际修改目录列表后为 true；旧库缺省 false。
	RootsUserSet bool `json:"roots_user_set,omitempty"`
}

// BuiltinTypes / BuiltinTimes 内置侧栏项的键与默认名（顺序即默认顺序）。
var BuiltinTypes = []FilterItem{
	{K: "", N: "全部", On: true},
	{K: "dir", N: "文件夹", On: true},
	{K: "doc", N: "文档", On: true},
	{K: "img", N: "图片", On: true},
	{K: "vid", N: "视频", On: true},
	{K: "aud", N: "音频", On: true},
	{K: "arc", N: "压缩包", On: true},
	{K: "oth", N: "其他", On: true},
}
var BuiltinTimes = []FilterItem{
	{K: "", N: "全部时间", On: true},
	{K: "today", N: "今天", On: true},
	{K: "7d", N: "最近 7 天", On: true},
	{K: "30d", N: "最近 30 天", On: true},
	{K: "older", N: "更早", On: true},
}

// Default 默认设置：每天 04:30 对账（与 v0.2 行为一致），侧栏全显，无自定义项。
func Default() Settings {
	return Settings{
		Sched:   Sched{Enabled: true, Freq: "daily", Minute: 30, Time: "04:30", Weekday: 1, Monthday: 1},
		Types:   append([]FilterItem(nil), BuiltinTypes...),
		Times:   append([]FilterItem(nil), BuiltinTimes...),
		Custom:  []CustomFilter{},
		Exclude: []string{},
		Roots:   []string{},
	}
}

// Validate 校验设置合法性（保存前必过）。
func (s *Settings) Validate() error {
	sc := s.Sched
	switch sc.Freq {
	case "hourly", "daily", "weekly", "monthly":
	default:
		return fmt.Errorf("频率非法：%q", sc.Freq)
	}
	if sc.Minute < 0 || sc.Minute > 59 {
		return fmt.Errorf("小时分钟非法：%d", sc.Minute)
	}
	if sc.Freq != "hourly" {
		if _, ok := parseHM(sc.Time); !ok {
			return fmt.Errorf("执行时间非法：%q（需 hh:mm）", sc.Time)
		}
	}
	if sc.Weekday < 0 || sc.Weekday > 6 {
		return fmt.Errorf("星期非法：%d", sc.Weekday)
	}
	if sc.Monthday < 0 || sc.Monthday > 28 {
		return fmt.Errorf("日期非法：%d（1–28 或 0=月末）", sc.Monthday)
	}
	if err := validateItems(s.Types, BuiltinTypes); err != nil {
		return fmt.Errorf("类型组：%w", err)
	}
	if err := validateItems(s.Times, BuiltinTimes); err != nil {
		return fmt.Errorf("时间组：%w", err)
	}
	seen := map[string]bool{}
	for i, c := range s.Custom {
		if strings.TrimSpace(c.N) == "" || len([]rune(c.N)) > 12 {
			return fmt.Errorf("自定义项 %d：名称需 1–12 字", i+1)
		}
		if strings.TrimSpace(c.Q) == "" {
			return fmt.Errorf("自定义项 %q：规则不能为空", c.N)
		}
		if _, err := query.Parse(c.Q); err != nil {
			return fmt.Errorf("自定义项 %q：规则语法错误：%v", c.N, err)
		}
		if seen[c.N] {
			return fmt.Errorf("自定义项名称重复：%q", c.N)
		}
		seen[c.N] = true
	}
	exSeen := map[string]bool{}
	for i, e := range s.Exclude {
		e = strings.TrimSpace(e)
		if e == "" {
			return fmt.Errorf("排除规则 %d：不能为空", i+1)
		}
		if exSeen[e] {
			return fmt.Errorf("排除规则重复：%q", e)
		}
		exSeen[e] = true
	}
	// 索引目录：绝对路径、不重复（Clean 后比较）；允许空列表（暂停索引，保留数据）。
	// 不要求目录存在：可能暂时未挂载/未授权，扫描时自动跳过并在 UI 标「不可读」。
	rSeen := map[string]bool{}
	for i, r := range s.Roots {
		r = strings.TrimSpace(r)
		if r == "" {
			return fmt.Errorf("索引目录 %d：不能为空", i+1)
		}
		if !filepath.IsAbs(r) {
			return fmt.Errorf("索引目录 %q：需绝对路径", r)
		}
		k := filepath.Clean(r)
		if rSeen[k] {
			return fmt.Errorf("索引目录重复：%q", r)
		}
		rSeen[k] = true
	}
	return nil
}

// validateItems 内置组：键集合必须与内置完全一致（不增不减）、不重复、
// 「全部」项（k=""）必须存在且恒显；名称非空。顺序自由。
func validateItems(items, builtin []FilterItem) error {
	want := map[string]bool{}
	for _, b := range builtin {
		want[b.K] = true
	}
	got := map[string]bool{}
	for _, it := range items {
		if !want[it.K] {
			return fmt.Errorf("未知内置键 %q", it.K)
		}
		if got[it.K] {
			return fmt.Errorf("内置键重复 %q", it.K)
		}
		got[it.K] = true
		if strings.TrimSpace(it.N) == "" {
			return fmt.Errorf("内置项 %q 名称不能为空", it.K)
		}
		if it.K == "" && !it.On {
			return fmt.Errorf("「全部」项固定显示，不能隐藏")
		}
	}
	if len(got) != len(want) {
		return fmt.Errorf("内置项缺失（需 %d 项，实 %d 项）", len(want), len(got))
	}
	return nil
}

func parseHM(t string) (hm [2]int, ok bool) {
	parts := strings.Split(strings.TrimSpace(t), ":")
	if len(parts) != 2 {
		return hm, false
	}
	h, e1 := strconv.Atoi(parts[0])
	m, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return hm, false
	}
	return [2]int{h, m}, true
}

// NextFire 计算下一次调度触发时刻。enabled=false 或非法时返回 ok=false。
// monthly 不存在 29/30/31 日问题：Monthday 限 1–28，0=月末最后一天。
func NextFire(sc Sched, now time.Time) (time.Time, bool) {
	if !sc.Enabled {
		return time.Time{}, false
	}
	if sc.Freq == "hourly" {
		if sc.Minute < 0 || sc.Minute > 59 {
			return time.Time{}, false
		}
		fire := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), sc.Minute, 0, 0, now.Location())
		if !fire.After(now) {
			fire = fire.Add(time.Hour)
		}
		return fire, true
	}
	hm, ok := parseHM(sc.Time)
	if !ok {
		return time.Time{}, false
	}
	switch sc.Freq {
	case "daily", "weekly", "monthly":
	default:
		return time.Time{}, false
	}
	fire := time.Date(now.Year(), now.Month(), now.Day(), hm[0], hm[1], 0, 0, now.Location())
	switch sc.Freq {
	case "daily":
		if !fire.After(now) {
			fire = fire.AddDate(0, 0, 1)
		}
	case "weekly":
		if sc.Weekday < 0 || sc.Weekday > 6 {
			return time.Time{}, false
		}
		add := (sc.Weekday - int(fire.Weekday()) + 7) % 7
		fire = fire.AddDate(0, 0, add)
		if !fire.After(now) {
			fire = fire.AddDate(0, 0, 7)
		}
	case "monthly":
		if sc.Monthday < 0 || sc.Monthday > 28 {
			return time.Time{}, false
		}
		setMonthday := func(t time.Time) time.Time {
			last := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, t.Location()).Day()
			day := sc.Monthday
			if day == 0 || day > last {
				day = last
			}
			return time.Date(t.Year(), t.Month(), day, hm[0], hm[1], 0, 0, t.Location())
		}
		fire = setMonthday(fire)
		if !fire.After(now) {
			fire = setMonthday(time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, now.Location()))
		}
	}
	return fire, true
}

// Summary 调度的 plain 语言摘要（前端状态卡复用同一语义）。
func Summary(sc Sched) string {
	if !sc.Enabled {
		return "已停用"
	}
	wd := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	switch sc.Freq {
	case "hourly":
		return fmt.Sprintf("每小时第 %d 分", sc.Minute)
	case "daily":
		return "每天 " + sc.Time
	case "weekly":
		return "每" + wd[sc.Weekday] + " " + sc.Time
	case "monthly":
		if sc.Monthday == 0 {
			return "每月最后一天 " + sc.Time
		}
		return fmt.Sprintf("每月 %d 日 %s", sc.Monthday, sc.Time)
	}
	return sc.Freq
}

// MergeExclude 系统默认排除 + 用户自定义（扫描/监听实际使用的完整排除表）。
func MergeExclude(custom []string) []string {
	out := append([]string(nil), config.DefaultExclude...)
	return append(out, custom...)
}

// NormalizeRoots 清洗索引目录列表：去空白、Clean、去重（保序）。
func NormalizeRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	seen := map[string]bool{}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		k := filepath.Clean(r)
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// InitialFromConfig 首次启动（库中无设置）时由命令行推导初始设置：
// -reconcile 作为每日时刻；-exclude 中超出系统默认的部分作为自定义排除；
// 启动推导/授权的索引目录预填 Roots（用户后续可在设置中增删）。
func InitialFromConfig(reconcileAt string, exclude, roots []string) Settings {
	s := Default()
	if _, ok := parseHM(reconcileAt); ok {
		s.Sched.Time = strings.TrimSpace(reconcileAt)
	}
	def := map[string]bool{}
	for _, d := range config.DefaultExclude {
		def[d] = true
	}
	for _, e := range exclude {
		e = strings.TrimSpace(e)
		if e != "" && !def[e] {
			s.Exclude = append(s.Exclude, e)
		}
	}
	s.Roots = NormalizeRoots(roots)
	if len(s.Roots) == 0 {
		// 未授权首启不是用户主动清空：保留 nil，授权后的重启可自动回填。
		s.Roots = nil
	}
	return s
}

// ShouldBackfillRoots 判断是否应以本次 fnOS 授权/推导目录回填设置。
// nil 始终可回填；早期版本未授权首启会留下 roots:[]，仅在没有索引数据且用户
// 未曾明确修改目录时补救，避免覆盖已有索引用户「清空目录、暂停索引」的选择。
func ShouldBackfillRoots(s Settings, detected []string, indexedEntries int64) bool {
	if len(detected) == 0 {
		return false
	}
	if s.Roots == nil {
		return true
	}
	return len(s.Roots) == 0 && !s.RootsUserSet && indexedEntries == 0
}

// Load 从索引库读设置。库中无设置或损坏时返回 Default 与 ok=false（调用方决定是否落初始值）。
func Load(st store.Store) (Settings, bool) {
	v, ok, err := st.Meta(MetaKey)
	if err != nil || !ok {
		return Default(), false
	}
	var s Settings
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return Default(), false
	}
	if err := s.Validate(); err != nil {
		return Default(), false
	}
	return s, true
}

// Save 校验并写入索引库（单键 JSON，事务性由 SetMeta 保证）。
func Save(st store.Store, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return st.SetMeta(MetaKey, string(b))
}
