package query

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kind 条件节点类型。
type Kind uint8

const (
	KindTerm   Kind = iota // 关键词（可含 * ? 通配），默认匹配文件名
	KindPath               // path: 全路径子串
	KindRegex              // regex: 正则（作用于文件名）
	KindSize               // size:
	KindDate               // dm: 修改时间
	KindExt                // ext: 扩展名（分号分隔）
	KindParent             // parent: 直接位于某目录下
)

// TypeFilter 类型限定（file:/folder:）。
type TypeFilter uint8

const (
	TypeBoth TypeFilter = iota
	TypeFiles
	TypeFolders
)

// Sort 排序方式。
type Sort uint8

const (
	SortNameAsc Sort = iota
	SortNameDesc
	SortPathAsc
	SortSizeAsc
	SortSizeDesc
	SortMtimeAsc
	SortMtimeDesc
)

var sortNames = map[string]Sort{
	"name":   SortNameAsc,
	"-name":  SortNameDesc,
	"path":   SortPathAsc,
	"size":   SortSizeAsc,
	"-size":  SortSizeDesc,
	"mtime":  SortMtimeAsc,
	"-mtime": SortMtimeDesc,
}

// SortFrom 解析排序参数；未识别返回 false，调用方用默认值。
func SortFrom(s string) (Sort, bool) {
	v, ok := sortNames[strings.ToLower(strings.TrimSpace(s))]
	return v, ok
}

// Node 单个条件节点。v0.0 各节点之间为 AND。
type Node struct {
	Kind   Kind
	Negate bool
	Text   string // Term/Path/Regex/Ext/Parent 的参数原文

	// size:
	SizeOp               string // ">" ">=" "<" "<=" "=" ".."
	SizeLo, SizeHi       int64
	HasSizeLo, HasSizeHi bool

	// date (Unix 秒):
	DateOp               string // ">" ">=" "<" "<=" ".."
	DateLo, DateHi       int64
	HasDateLo, HasDateHi bool
}

// HasWildcard 该节点是否为通配词（决定走 GLOB/LIKE 路径而非 trigram）。
func (n Node) HasWildcard() bool {
	return n.Kind == KindTerm && strings.ContainsAny(n.Text, "*?")
}

// Query 解析结果。Limit/Offset/Sort 由 API 层填充，Parse 不管。
type Query struct {
	Raw    string
	Nodes  []Node
	Type   TypeFilter
	Limit  int
	Offset int
	Sort   Sort

	// SkipTotal 仅用于「加载更多」：总数已由首页获得时跳过重复 count(*)。
	// 零值 false 保持 Store.Search 与既有 API 的默认行为不变。
	SkipTotal bool

	// UI 侧栏筛选（v0.1，API 层填充；空为零条件）：
	// Kind: ""/dir/doc/img/vid/aud/arc/oth；
	// MT:   ""/today/7d/30d/older（修改时间窗口，older = 30 天前）。
	Kind string
	MT   string
}

// Parse 解析 FSearch 语法 v0.0 子集（核实自官方 wiki 2026-04 版）。
// 支持：空格 AND、! 取反、* ? 通配、"…" 整词、file:/folder:/path:/parent:/regex:/ext:/size:/dm:。
// 查询为空时返回零条件 Query（匹配所有条目）。
func Parse(s string) (*Query, error) {
	toks, err := tokenize(s)
	if err != nil {
		return nil, err
	}
	q := &Query{Raw: s}
	for _, t := range toks {
		switch t {
		case "AND", "&&":
			continue
		case "OR", "||", "(", ")":
			return nil, fmt.Errorf("OR/分组组合在 v0.1 提供：%q", t)
		}
		neg := strings.HasPrefix(t, "!")
		if neg {
			t = t[1:]
			if t == "" {
				continue
			}
		}
		key, val, _ := strings.Cut(t, ":")
		switch strings.ToLower(key) {
		case "file", "files":
			q.Type = TypeFiles
			if val != "" {
				q.Nodes = append(q.Nodes, Node{Kind: KindTerm, Negate: neg, Text: val})
			}
		case "folder", "folders":
			q.Type = TypeFolders
			if val != "" {
				q.Nodes = append(q.Nodes, Node{Kind: KindTerm, Negate: neg, Text: val})
			}
		case "path":
			if err := needVal("path", val); err != nil {
				return nil, err
			}
			q.Nodes = append(q.Nodes, Node{Kind: KindPath, Negate: neg, Text: val})
		case "parent":
			if err := needVal("parent", val); err != nil {
				return nil, err
			}
			p := strings.TrimRight(val, "/")
			if p == "" && strings.HasPrefix(val, "/") {
				p = "/" // parent:/ 命中顶层目录
			}
			q.Nodes = append(q.Nodes, Node{Kind: KindParent, Negate: neg, Text: p})
		case "regex":
			if err := needVal("regex", val); err != nil {
				return nil, err
			}
			if _, cerr := regexp.Compile(val); cerr != nil {
				return nil, fmt.Errorf("regex: %w", cerr)
			}
			if neg {
				return nil, fmt.Errorf("!regex 取反在 v0.1 提供")
			}
			q.Nodes = append(q.Nodes, Node{Kind: KindRegex, Text: val})
		case "ext":
			if err := needVal("ext", val); err != nil {
				return nil, err
			}
			q.Nodes = append(q.Nodes, Node{Kind: KindExt, Negate: neg, Text: strings.ToLower(strings.TrimSpace(val))})
		case "size":
			n, serr := parseSize(val)
			if serr != nil {
				return nil, fmt.Errorf("size: %w", serr)
			}
			n.Negate = neg
			q.Nodes = append(q.Nodes, n)
		case "dm", "datemodified":
			n, derr := parseDate(val, time.Now())
			if derr != nil {
				return nil, fmt.Errorf("dm: %w", derr)
			}
			n.Negate = neg
			q.Nodes = append(q.Nodes, n)
		case "case", "nocase", "exact", "nopath", "noregex":
			return nil, fmt.Errorf("修饰符 %s: 在 v0.1 提供", key)
		default:
			// 键未识别（如 http://xxx）或普通词：整词处理
			q.Nodes = append(q.Nodes, Node{Kind: KindTerm, Negate: neg, Text: t})
		}
	}
	return q, nil
}

func needVal(name, val string) error {
	if strings.TrimSpace(val) == "" {
		return fmt.Errorf("%s: 缺少参数", name)
	}
	return nil
}

// tokenize 按空格切分；双引号内空格不切分；反斜杠转义下一字符。
func tokenize(s string) ([]string, error) {
	var toks []string
	var cur strings.Builder
	inQuote, hasTok := false, false
	flush := func() {
		if hasTok {
			toks = append(toks, cur.String())
			cur.Reset()
			hasTok = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			if i+1 >= len(s) {
				return nil, fmt.Errorf("表达式以 \\ 结尾")
			}
			i++
			switch s[i] {
			case ' ', '\t', '"', '\\':
				cur.WriteByte(s[i]) // 语法字符转义：剥掉反斜杠
			default:
				cur.WriteByte('\\') // 保留原样（regex 的 \. \d 等）
				cur.WriteByte(s[i])
			}
			hasTok = true
		case c == '"':
			inQuote = !inQuote
			hasTok = true
		case c == ' ' || c == '\t':
			if inQuote {
				cur.WriteByte(c)
			} else {
				flush()
			}
		default:
			cur.WriteByte(c)
			hasTok = true
		}
	}
	if inQuote {
		return nil, fmt.Errorf("未闭合的引号")
	}
	flush()
	return toks, nil
}

// ---- size ----

func parseSize(val string) (Node, error) {
	n := Node{Kind: KindSize}
	v := strings.TrimSpace(val)
	if v == "" {
		return n, fmt.Errorf("缺少参数")
	}
	op := ""
	for _, o := range []string{"<=", ">=", ">", "<", "="} {
		if strings.HasPrefix(v, o) {
			op = o
			v = strings.TrimSpace(v[len(o):])
			break
		}
	}
	if a, b, found := strings.Cut(v, ".."); found {
		if op != "" {
			return n, fmt.Errorf("比较符与范围不能同用：%q", val)
		}
		lo, err := sizeUnit(a)
		if err != nil {
			return n, err
		}
		hi, err := sizeUnit(b)
		if err != nil {
			return n, err
		}
		n.SizeOp, n.SizeLo, n.SizeHi = "..", lo, hi
		n.HasSizeLo, n.HasSizeHi = true, true
		return n, nil
	}
	x, err := sizeUnit(v)
	if err != nil {
		return n, err
	}
	if op == "" {
		op = "="
	}
	switch op {
	case ">", ">=":
		n.SizeOp, n.SizeLo, n.HasSizeLo = op, x, true
	case "<", "<=":
		n.SizeOp, n.SizeHi, n.HasSizeHi = op, x, true
	default: // "="：精确等于
		n.SizeOp, n.SizeLo, n.HasSizeLo = "=", x, true
	}
	return n, nil
}

// sizeUnit 解析数值+单位。只接受整数；单位 k/m/g/t（可带 b，不区分大小写，按 1024 计）。
func sizeUnit(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("空数值")
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	numStr, suf := s[:i], s[i:]
	if numStr == "" {
		return 0, fmt.Errorf("缺少数值：%q", s)
	}
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("数值越界：%q", s)
	}
	m := int64(1)
	switch suf {
	case "", "b":
	case "k", "kb":
		m = 1024
	case "m", "mb":
		m = 1024 * 1024
	case "g", "gb":
		m = 1024 * 1024 * 1024
	case "t", "tb":
		m = 1024 * 1024 * 1024 * 1024
	default:
		return 0, fmt.Errorf("无法识别单位：%q", suf)
	}
	if n > (1<<62)/m {
		return 0, fmt.Errorf("数值越界：%q", s)
	}
	return n * m, nil
}

// ---- date ----

type dateLayout struct {
	layout string
	gran   int // 1 年 2 月 3 日 4 时 5 分 6 秒
}

var dateLayouts = []dateLayout{
	{"2006-01-02 15:04:05", 6},
	{"2006-01-02 15:04", 5},
	{"2006-01-02 15", 4},
	{"2006-01-02", 3},
	{"2006-01", 2},
	{"2006", 1},
}

func dateTime(v string, now time.Time) (time.Time, int, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "today":
		return startOfDay(now), 3, nil
	case "yesterday":
		return startOfDay(now.AddDate(0, 0, -1)), 3, nil
	}
	for _, l := range dateLayouts {
		if t, err := time.ParseInLocation(l.layout, strings.TrimSpace(v), time.Local); err == nil {
			return t, l.gran, nil
		}
	}
	return time.Time{}, 0, fmt.Errorf("无法识别日期：%q（last-N 时间段在 v0.1 提供）", v)
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// endOf 返回该粒度区间的最后一秒（含）。
func endOf(t time.Time, gran int) time.Time {
	loc := t.Location()
	switch gran {
	case 1:
		return time.Date(t.Year()+1, 1, 1, 0, 0, 0, 0, loc).Add(-time.Second)
	case 2:
		return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc).Add(-time.Second)
	case 3:
		return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc).Add(-time.Second)
	case 4:
		return t.Add(time.Hour - time.Second) // DST 场景近似，误差 ≤1h
	case 5:
		return t.Add(time.Minute - time.Second)
	default:
		return t
	}
}

func parseDate(val string, now time.Time) (Node, error) {
	n := Node{Kind: KindDate}
	v := strings.TrimSpace(val)
	if v == "" {
		return n, fmt.Errorf("缺少参数")
	}
	op := ""
	for _, o := range []string{"<=", ">=", ">", "<", "="} {
		if strings.HasPrefix(v, o) {
			op = o
			v = strings.TrimSpace(v[len(o):])
			break
		}
	}
	if op != "" && strings.Contains(v, "..") {
		return n, fmt.Errorf("比较符与范围不能同用：%q", val)
	}
	lo, hi, err := dateRange(v, now)
	if err != nil {
		return n, err
	}
	switch op {
	case "", "=":
		n.DateOp, n.DateLo, n.DateHi = "..", lo, hi
		n.HasDateLo, n.HasDateHi = true, true
	case ">":
		n.DateOp, n.DateLo, n.HasDateLo = ">", hi+1, true
	case ">=":
		n.DateOp, n.DateLo, n.HasDateLo = ">=", lo, true
	case "<":
		n.DateOp, n.DateHi, n.HasDateHi = "<", lo-1, true
	case "<=":
		n.DateOp, n.DateHi, n.HasDateHi = "<=", hi, true
	}
	return n, nil
}

// dateRange 返回 [start, end]（含），单值即其所在粒度的整段区间。
func dateRange(v string, now time.Time) (lo, hi int64, err error) {
	if a, b, found := strings.Cut(v, ".."); found {
		ta, _, errA := dateTime(a, now) // 起点即区间起点，粒度无需展开
		if errA != nil {
			return 0, 0, errA
		}
		tb, gb, errB := dateTime(b, now)
		if errB != nil {
			return 0, 0, errB
		}
		return ta.Unix(), endOf(tb, gb).Unix(), nil
	}
	t, g, errT := dateTime(v, now)
	if errT != nil {
		return 0, 0, errT
	}
	return t.Unix(), endOf(t, g).Unix(), nil
}
