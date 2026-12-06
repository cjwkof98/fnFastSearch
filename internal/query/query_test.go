package query_test

import (
	"testing"
	"time"

	"fnsearch/internal/query"
)

func mustParse(t *testing.T, s string) *query.Query {
	t.Helper()
	q, err := query.Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q) 意外伤错: %v", s, err)
	}
	return q
}

func TestParseTerms(t *testing.T) {
	q := mustParse(t, "hello world")
	if len(q.Nodes) != 2 {
		t.Fatalf("期望 2 个条件（空格 AND），得到 %d", len(q.Nodes))
	}
	if q.Nodes[0].Kind != query.KindTerm || q.Nodes[0].Text != "hello" || q.Nodes[0].Negate {
		t.Errorf("第一个条件异常: %+v", q.Nodes[0])
	}
	if q.Nodes[1].Kind != query.KindTerm || q.Nodes[1].Text != "world" {
		t.Errorf("第二个条件异常: %+v", q.Nodes[1])
	}
	if q.Type != query.TypeBoth {
		t.Errorf("默认类型应为 TypeBoth，得到 %v", q.Type)
	}
}

func TestParseNegateAndWildcard(t *testing.T) {
	q := mustParse(t, "!hello *.pdf a?c")
	if !q.Nodes[0].Negate {
		t.Errorf("!hello 应取反")
	}
	if q.Nodes[1].HasWildcard() != true || q.Nodes[1].Text != "*.pdf" {
		t.Errorf("*.pdf 应识别为通配: %+v", q.Nodes[1])
	}
	if !q.Nodes[2].HasWildcard() {
		t.Errorf("a?c 应识别为通配")
	}
}

func TestParseTypeFilter(t *testing.T) {
	q := mustParse(t, "file:report")
	if q.Type != query.TypeFiles || len(q.Nodes) != 1 || q.Nodes[0].Text != "report" {
		t.Errorf("file:report 解析异常: Type=%v Nodes=%+v", q.Type, q.Nodes)
	}
	q = mustParse(t, "folder:")
	if q.Type != query.TypeFolders || len(q.Nodes) != 0 {
		t.Errorf("folder: 应仅设类型: Type=%v Nodes=%d", q.Type, len(q.Nodes))
	}
}

func TestParsePathParentExt(t *testing.T) {
	q := mustParse(t, "path:media parent:/vol1/media/ ext:jpg;PNG")
	if q.Nodes[0].Kind != query.KindPath || q.Nodes[0].Text != "media" {
		t.Errorf("path: 异常: %+v", q.Nodes[0])
	}
	if q.Nodes[1].Kind != query.KindParent || q.Nodes[1].Text != "/vol1/media" {
		t.Errorf("parent: 应去掉结尾斜杠: %+v", q.Nodes[1])
	}
	if q.Nodes[2].Kind != query.KindExt || q.Nodes[2].Text != "jpg;png" {
		t.Errorf("ext: 应小写化: %+v", q.Nodes[2])
	}
}

func TestParseSize(t *testing.T) {
	kb, mb, gb := int64(1024), int64(1024*1024), int64(1024*1024*1024)
	cases := []struct {
		in           string
		op           string
		lo, hi       int64
		hasLo, hasHi bool
	}{
		{"size:>20gb", ">", 20 * gb, 0, true, false},
		{"size:>=1kb", ">=", kb, 0, true, false},
		{"size:<100", "<", 0, 100, false, true},
		{"size:<=100b", "<=", 0, 100, false, true},
		{"size:5mb", "=", 5 * mb, 0, true, false},
		{"size:1mb..5gb", "..", mb, 5 * gb, true, true},
	}
	for _, c := range cases {
		q := mustParse(t, c.in)
		if len(q.Nodes) != 1 {
			t.Fatalf("%s: 期望 1 个条件，得到 %d", c.in, len(q.Nodes))
		}
		n := q.Nodes[0]
		if n.Kind != query.KindSize || n.SizeOp != c.op ||
			n.SizeLo != c.lo || n.SizeHi != c.hi ||
			n.HasSizeLo != c.hasLo || n.HasSizeHi != c.hasHi {
			t.Errorf("%s: 解析异常: %+v", c.in, n)
		}
	}
}

func TestParseDate(t *testing.T) {
	loc := time.Local
	// 固定日期，避免依赖当前时间
	year2024 := time.Date(2024, 1, 1, 0, 0, 0, 0, loc)
	yearEnd := time.Date(2025, 1, 1, 0, 0, 0, 0, loc).Add(-time.Second)
	q := mustParse(t, "dm:2024")
	n := q.Nodes[0]
	if n.Kind != query.KindDate || n.DateOp != ".." ||
		n.DateLo != year2024.Unix() || n.DateHi != yearEnd.Unix() {
		t.Errorf("dm:2024 应覆盖全年: %+v", n)
	}
	// 范围
	jan := time.Date(2024, 1, 1, 0, 0, 0, 0, loc)
	junEnd := time.Date(2024, 7, 1, 0, 0, 0, 0, loc).Add(-time.Second)
	q = mustParse(t, "dm:2024-01..2024-06")
	n = q.Nodes[0]
	if n.DateOp != ".." || n.DateLo != jan.Unix() || n.DateHi != junEnd.Unix() {
		t.Errorf("dm 范围解析异常: %+v", n)
	}
	// 比较符：日期语义（> 当天 = 次日 0 点起）
	dayEnd := time.Date(2026, 1, 2, 0, 0, 0, 0, loc).Add(-time.Second)
	q = mustParse(t, "dm:>2026-01-01")
	n = q.Nodes[0]
	if n.DateOp != ">" || n.DateLo != dayEnd.Add(time.Second).Unix() {
		t.Errorf("dm:>2026-01-01 解析异常（应为次日 0 点）: %+v", n)
	}
	// today：用当前时间推当天 0 点（与实现同源）
	now := time.Now()
	today0 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	q = mustParse(t, "dm:today")
	n = q.Nodes[0]
	if n.DateOp != ".." || n.DateLo != today0.Unix() {
		t.Errorf("dm:today 异常: %+v", n)
	}
}

func TestParseRegex(t *testing.T) {
	q := mustParse(t, `regex:".+\.pdf$"`)
	n := q.Nodes[0]
	if n.Kind != query.KindRegex || n.Text != `.+\.pdf$` {
		t.Errorf("regex 解析异常: %+v（引号应被剥离）", n)
	}
}

func TestParseQuotingAndEscaping(t *testing.T) {
	q := mustParse(t, `"my folder" pdf`)
	if len(q.Nodes) != 2 || q.Nodes[0].Text != "my folder" {
		t.Errorf("引号短语解析异常: %+v", q.Nodes)
	}
	q = mustParse(t, `my\ folder`)
	if len(q.Nodes) != 1 || q.Nodes[0].Text != "my folder" {
		t.Errorf("反斜杠转义解析异常: %+v", q.Nodes)
	}
}

func TestParseUnknownKeyAsTerm(t *testing.T) {
	// 未识别的键（如网址）应整词处理而非报错
	q := mustParse(t, "http://example.com")
	if len(q.Nodes) != 1 || q.Nodes[0].Kind != query.KindTerm || q.Nodes[0].Text != "http://example.com" {
		t.Errorf("未识别键应按整词处理: %+v", q.Nodes)
	}
}

func TestParseErrors(t *testing.T) {
	bad := []string{
		"a OR b",      // OR v1.1
		"(",           // 分组 v1.1
		`"unclosed`,   // 引号未闭合
		"size:",       // 缺参数
		"size:abc",    // 单位无法识别
		"size:>5..10", // 比较符与范围同用
		"dm:nonsense", // 日期无法识别
		"dm:",         // 缺参数
		"ext:",        // 缺参数
		`regex:(`,     // 正则编译失败
		"case:foo",    // 修饰符 v1.1
		`bad\`,        // 结尾裸反斜杠
	}
	for _, s := range bad {
		if _, err := query.Parse(s); err == nil {
			t.Errorf("Parse(%q) 应报错，实际成功", s)
		}
	}
}

func TestSortFrom(t *testing.T) {
	if s, ok := query.SortFrom("-mtime"); !ok || s != query.SortMtimeDesc {
		t.Errorf("-mtime 应为 MtimeDesc")
	}
	if s, ok := query.SortFrom("path"); !ok || s != query.SortPathAsc {
		t.Errorf("path 应为 PathAsc")
	}
	if _, ok := query.SortFrom("bogus"); ok {
		t.Errorf("未知排序应返回 false")
	}
}
