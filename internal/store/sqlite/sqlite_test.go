package sqlite_test

import (
	"path/filepath"
	"testing"
	"time"

	"fnsearch/internal/model"
	"fnsearch/internal/query"
	"fnsearch/internal/store"
	"fnsearch/internal/store/sqlite"
)

const gb = int64(1024 * 1024 * 1024)

func openStore(t *testing.T) *sqlite.SQLite {
	t.Helper()
	s := sqlite.New()
	if err := s.Open(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatalf("打开索引库失败: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func up(path string, dir bool, size int64, mt time.Time) model.Change {
	return model.Change{
		Op:     model.OpUpsert,
		Path:   path,
		Name:   filepath.Base(path),
		Parent: filepath.Dir(path),
		IsDir:  dir,
		Size:   size,
		Mtime:  mt.Unix(),
	}
}

// seedFixture 构造一棵树：
//
//	/vol1            dir
//	/vol1/docs       dir
//	  report.txt     100B  mtime=2025-01-02（走 trigram）
//	  report2.txt    200B  mtime=2025-01-02
//	  photo.jpg      5MB   mtime=2026-06-01
//	  预算表.xlsx    1KB   mtime=2026-06-01（验证中文与 2 字符搜索）
//	/vol1/big.bin    5GB   mtime=2025-01-02
func seedFixture(t *testing.T, s *sqlite.SQLite) (vol1, docs string) {
	t.Helper()
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local)
	t2 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local)
	vol1 = "/vol1"
	docs = "/vol1/docs"
	if filepath.Separator == '\\' { // Windows 下用本机分隔风格，验证路径逻辑可移植
		vol1 = filepath.Join(string(filepath.Separator), "vol1")
		docs = filepath.Join(vol1, "docs")
	}
	batch := []model.Change{
		up(vol1, true, 0, t1),
		up(docs, true, 0, t1),
		up(filepath.Join(docs, "report.txt"), false, 100, t1),
		up(filepath.Join(docs, "report2.txt"), false, 200, t1),
		up(filepath.Join(docs, "photo.jpg"), false, 5*1024*1024, t2),
		up(filepath.Join(docs, "预算表.xlsx"), false, 1024, t2),
		up(filepath.Join(vol1, "big.bin"), false, 5*gb, t1),
	}
	if err := s.Apply(batch); err != nil {
		t.Fatalf("Apply 失败: %v", err)
	}
	return vol1, docs
}

func search(t *testing.T, s *sqlite.SQLite, qs string, fn func(q *query.Query)) store.Result {
	t.Helper()
	q, err := query.Parse(qs)
	if err != nil {
		t.Fatalf("Parse(%q): %v", qs, err)
	}
	if fn != nil {
		fn(q)
	}
	res, err := s.Search(q)
	if err != nil {
		t.Fatalf("Search(%q): %v", qs, err)
	}
	return res
}

func expectTotal(t *testing.T, s *sqlite.SQLite, qs string, want int64) {
	t.Helper()
	res := search(t, s, qs, nil)
	if res.Total != want {
		t.Errorf("q=%q 期望 total=%d 实际=%d", qs, want, res.Total)
	}
}

func TestApplyAndSearch(t *testing.T) {
	s := openStore(t)
	_, docs := seedFixture(t, s)

	expectTotal(t, s, "report", 2)         // trigram 子串
	expectTotal(t, s, "port.txt", 1)       // 子串跨词
	expectTotal(t, s, "zzz", 0)            // 无命中
	expectTotal(t, s, "*.jpg", 1)          // 通配
	expectTotal(t, s, "file report", 2)    // 类型限定
	expectTotal(t, s, "folder report", 0)  // 目录中无 report
	expectTotal(t, s, "预算", 1)             // 中文 trigram
	expectTotal(t, s, "xlsx", 1)           // 扩展名即子串
	expectTotal(t, s, "path:docs", 5)      // 路径含 docs：目录自身+4 个文件
	expectTotal(t, s, "path:vol1", 7)      // 全部
	expectTotal(t, s, "ext:txt;jpg", 3)    // 扩展名集合
	expectTotal(t, s, "size:>1gb", 1)      // big.bin
	expectTotal(t, s, "size:1gb..10gb", 1) // 范围
	expectTotal(t, s, "size:100", 1)       // 精确
	// FSearch 语义：size 同样作用于目录（目录 size=0），限定文件需加 file:
	expectTotal(t, s, "file size:<=200 !report2", 1) // 命中 report.txt
	// t1 条目共 5 个：vol1、docs 两个目录 + report/report2/big.bin
	expectTotal(t, s, "dm:2025-01-02", 5)
	expectTotal(t, s, "dm:>2026-01-01", 2) // photo.jpg 与 预算表.xlsx
	expectTotal(t, s, "dm:2025", 5)
	expectTotal(t, s, `regex:"^big"`, 1)  // 正则后置过滤
	expectTotal(t, s, "report !port2", 1) // report.txt

	// parent: 直接子项（用本机分隔风格，与入库路径一致）
	res := search(t, s, "parent:"+docs, nil)
	if res.Total != 4 {
		t.Errorf("parent 命中 docs 直接子项期望 4，实际 %d", res.Total)
	}

	// 分页与排序（名字序：report.txt < report2.txt，因 '.' < '2'）
	res = search(t, s, "report", func(q *query.Query) { q.Limit, q.Offset = 1, 1 })
	if res.Total != 2 || len(res.Items) != 1 || res.Items[0].Name != "report2.txt" {
		t.Errorf("分页异常: total=%d items=%+v", res.Total, res.Items)
	}

	// 短词 LIKE 兜底（"bi" 命中 big.bin）
	expectTotal(t, s, "bi", 1)

	// 未知修饰键不报错，按整词
	expectTotal(t, s, "notafile:report", 0)
}

func TestCountAndMeta(t *testing.T) {
	s := openStore(t)
	seedFixture(t, s)
	files, dirs, err := s.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if files != 5 || dirs != 2 {
		t.Errorf("Count 期望 5 文件/2 目录，实际 %d/%d", files, dirs)
	}
	if _, ok, _ := s.Meta("nope"); ok {
		t.Errorf("不存在的 meta 应返回 ok=false")
	}
	if err := s.SetMeta("k", "v1"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if err := s.SetMeta("k", "v2"); err != nil { // 覆盖
		t.Fatalf("SetMeta 覆盖: %v", err)
	}
	if v, ok, err := s.Meta("k"); err != nil || !ok || v != "v2" {
		t.Errorf("Meta 读取异常: v=%q ok=%v err=%v", v, ok, err)
	}
}

func TestSubtreeRemove(t *testing.T) {
	s := openStore(t)
	vol1, docs := seedFixture(t, s)

	// 删除 docs 整个子树（级联），big.bin 保留
	if err := s.Apply([]model.Change{{Op: model.OpRemove, Path: docs}}); err != nil {
		t.Fatalf("Apply 删除失败: %v", err)
	}
	expectTotal(t, s, "report", 0)
	expectTotal(t, s, "docs", 0) // 目录自身也应消失
	expectTotal(t, s, "big", 1)
	files, dirs, _ := s.Count()
	if files != 1 || dirs != 1 {
		t.Errorf("删除后 Count 期望 1/1，实际 %d/%d", files, dirs)
	}

	// 子目录删除不影响同级：再删 vol1 应清空
	if err := s.Apply([]model.Change{{Op: model.OpRemove, Path: vol1}}); err != nil {
		t.Fatalf("Apply 删除 vol1: %v", err)
	}
	expectTotal(t, s, "big", 0)
	expectTotal(t, s, "path:vol1", 0)
}

func TestReconcile(t *testing.T) {
	s := openStore(t)
	_, docs := seedFixture(t, s)
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local)
	t2 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local)
	vol1 := "/vol1"
	if filepath.Separator == '\\' {
		vol1 = filepath.Join(string(filepath.Separator), "vol1")
	}

	// 新树：photo.jpg 尺寸变化；report.txt 消失；新增 readme.md；其余不变
	fresh := []model.Entry{
		up(vol1, true, 0, t1).ToEntry(),
		up(docs, true, 0, t1).ToEntry(),
		up(filepath.Join(docs, "report2.txt"), false, 200, t1).ToEntry(),
		up(filepath.Join(docs, "photo.jpg"), false, 6*1024*1024, t2).ToEntry(), // 尺寸变
		up(filepath.Join(docs, "预算表.xlsx"), false, 1024, t2).ToEntry(),
		up(filepath.Join(docs, "readme.md"), false, 5, t2).ToEntry(), // 新增
		up(filepath.Join(vol1, "big.bin"), false, 5*gb, t1).ToEntry(),
	}
	sum, err := s.Reconcile(fresh)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if sum.Scanned != 7 || sum.Upserted != 2 || sum.Deleted != 1 {
		t.Errorf("Reconcile 统计异常: %+v", sum)
	}
	// 校验：report.txt 没了，readme 有，photo 新尺寸生效
	expectTotal(t, s, "report.txt", 0)
	expectTotal(t, s, "readme", 1)
	res := search(t, s, "photo", nil)
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].Size != 6*1024*1024 {
		t.Errorf("photo.jpg 尺寸应更新为 6MB: %+v", res.Items)
	}
	// 幂等：重复对账同树应零变更
	sum, err = s.Reconcile(fresh)
	if err != nil {
		t.Fatalf("Reconcile 二次: %v", err)
	}
	if sum.Upserted != 0 || sum.Deleted != 0 {
		t.Errorf("Reconcile 应幂等: %+v", sum)
	}
}

func TestUpdateInPlaceRebuildFts(t *testing.T) {
	// 同路径 upsert 两次（改名/改尺寸场景），fts 应随之更新，旧词不再命中
	s := openStore(t)
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local)
	p := "/vol1/oldname.txt"
	if filepath.Separator == '\\' {
		p = filepath.Join(string(filepath.Separator), "vol1", "oldname.txt")
	}
	if err := s.Apply([]model.Change{up(p, false, 1, t1)}); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s, "oldname", 1)
	if err := s.Apply([]model.Change{up(p, false, 1, t1)}); err != nil { // 原地重写
		t.Fatal(err)
	}
	expectTotal(t, s, "oldname", 1) // 仍是 1 而非 2 —— fts 无重复行
}

// TestRenameKeepsFtsInSync 覆盖手工同步最易错的分支：同路径改名时，
// 外部内容 FTS 必须按「旧值」摘除再插新值；删除同理。用 integrity-check 强校验。
func TestRenameKeepsFtsInSync(t *testing.T) {
	s := openStore(t)
	sep := string(filepath.Separator)
	p := sep + "vol1" + sep + "oldname.txt"
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local)
	if err := s.Apply([]model.Change{up(p, false, 1, t1)}); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s, "oldname", 1)
	ch := up(p, false, 1, t1)
	ch.Name = "newname.txt" // 故意与 path 末段不一致，专门走改名分支
	if err := s.Apply([]model.Change{ch}); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s, "oldname", 0)
	expectTotal(t, s, "newname", 1)
	if _, err := s.RawExec("INSERT INTO fts(fts) VALUES('integrity-check')"); err != nil {
		t.Errorf("改名后 FTS 失同步: %v", err)
	}
	if err := s.Apply([]model.Change{{Op: model.OpRemove, Path: p}}); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s, "newname", 0)
	if _, err := s.RawExec("INSERT INTO fts(fts) VALUES('integrity-check')"); err != nil {
		t.Errorf("删除后 FTS 失同步: %v", err)
	}
}

// seedKindFixture 构造侧栏类型/时间覆盖面：
// 2 目录；文件按类型各一（doc/img/vid/aud/arc/oth），mtime 两种（近期/远期）。
func seedKindFixture(t *testing.T, s *sqlite.SQLite) {
	t.Helper()
	now := time.Now()
	recent := now.Add(-2 * 24 * time.Hour)   // 近 7 天内
	oldish := now.Add(-100 * 24 * time.Hour) // 30 天前（older 桶）
	join := filepath.Join
	root := join(string(filepath.Separator), "k")
	if filepath.Separator != '\\' {
		root = "/k"
	}
	batch := []model.Change{
		up(root, true, 0, recent),
		up(join(root, "sub"), true, 0, oldish),
		up(join(root, "a.pdf"), false, 10, recent), // doc 近期
		up(join(root, "b.jpg"), false, 20, recent), // img 近期
		up(join(root, "c.mp4"), false, 30, oldish), // vid 远期
		up(join(root, "d.mp3"), false, 40, oldish), // aud 远期
		up(join(root, "e.zip"), false, 50, recent), // arc 近期
		up(join(root, "f.xyz"), false, 60, oldish), // oth 远期
		up(join(root, "g.txt"), false, 70, now),    // doc 今天
	}
	if err := s.Apply(batch); err != nil {
		t.Fatalf("Apply 失败: %v", err)
	}
}

func TestKindFilterAndFacets(t *testing.T) {
	s := openStore(t)
	seedKindFixture(t, s)

	// kind 筛选：Search 直接走侧栏字段
	type kc struct {
		kind string
		want int64
	}
	for _, c := range []kc{
		{"dir", 2}, {"doc", 2}, {"img", 1}, {"vid", 1}, {"aud", 1}, {"arc", 1}, {"oth", 1},
	} {
		res := search(t, s, "", func(q *query.Query) { q.Kind = c.kind })
		if res.Total != c.want {
			t.Errorf("kind=%s 期望 %d 实际 %d", c.kind, c.want, res.Total)
		}
	}

	// mt 筛选：today=1(g.txt)，7d=5(a/b/e/recent 目录+g)，30d=5，older=4
	for _, c := range []kc{
		{"today", 1}, {"7d", 5}, {"30d", 5}, {"older", 4},
	} {
		res := search(t, s, "", func(q *query.Query) { q.MT = c.kind })
		if res.Total != c.want {
			t.Errorf("mt=%s 期望 %d 实际 %d", c.kind, c.want, res.Total)
		}
	}

	// 叠加：doc + 今天 → 仅 g.txt
	res := search(t, s, "", func(q *query.Query) { q.Kind, q.MT = "doc", "today" })
	if res.Total != 1 {
		t.Errorf("doc+today 期望 1 实际 %d", res.Total)
	}

	// Facets 计数语义：
	// 不选任何侧栏 → kinds 是全集（dir2/doc2/img1/vid1/aud1/arc1/oth1）
	// times: today=1, d7=5, d30=5, older=4
	q, err := query.Parse("")
	if err != nil {
		t.Fatal(err)
	}
	fc, err := s.Facets(q, "", "")
	if err != nil {
		t.Fatalf("Facets: %v", err)
	}
	for k, want := range map[string]int64{"dir": 2, "doc": 2, "img": 1, "vid": 1, "aud": 1, "arc": 1, "oth": 1} {
		if fc.Kinds[k] != want {
			t.Errorf("Kinds[%s] 期望 %d 实际 %d", k, want, fc.Kinds[k])
		}
	}
	for k, want := range map[string]int64{"today": 1, "d7": 5, "d30": 5, "older": 4} {
		if fc.Times[k] != want {
			t.Errorf("Times[%s] 期望 %d 实际 %d", k, want, fc.Times[k])
		}
	}

	// 选中 kind=doc 后：Kinds 计数仍按全集（不含 kind 维），
	// 但 Times 在 kind=doc 基础上算：today=1(g.txt), 7d=2(a.pdf+g.txt)
	fc, err = s.Facets(q, "doc", "")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Kinds["doc"] != 2 {
		t.Errorf("选中 doc 后 Kinds[doc] 仍应为 2，实际 %d", fc.Kinds["doc"])
	}
	if fc.Times["today"] != 1 || fc.Times["d7"] != 2 || fc.Times["older"] != 0 {
		t.Errorf("doc 维度 Times 异常: %+v", fc.Times)
	}

	// 选中 mt=7d 后：Times 仍按全集口径，Kinds 在 7d 基础上算
	// 7d 命中：a.pdf(doc) b.jpg(img) e.zip(arc) g.txt(doc) + subdir(dir)
	fc, err = s.Facets(q, "", "7d")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Times["d7"] != 5 {
		t.Errorf("选中 7d 后 Times[d7] 仍应为 5，实际 %d", fc.Times["d7"])
	}
	if fc.Kinds["doc"] != 2 || fc.Kinds["img"] != 1 || fc.Kinds["arc"] != 1 || fc.Kinds["vid"] != 0 {
		t.Errorf("7d 维度 Kinds 异常: %+v", fc.Kinds)
	}
}

func TestKindMigrationFromV00(t *testing.T) {
	// 模拟 v0.0 老库（无 kind 列）：建旧表 → 原生 INSERT → 重新 Open 应补列回填
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "old.db")
	s0 := sqlite.New()
	if err := s0.Open(dbPath); err != nil {
		t.Fatal(err)
	}
	fail := func(err error) { _ = s0.Close(); t.Fatal(err) }
	// drop 重建旧结构（无 kind，模拟 v0.0 的 entries）
	if _, err := s0.RawExec("DROP TABLE entries"); err != nil {
		fail(err)
	}
	old := `CREATE TABLE entries (
		id INTEGER PRIMARY KEY, path TEXT NOT NULL UNIQUE, name TEXT NOT NULL,
		parent TEXT NOT NULL, is_dir INTEGER NOT NULL, size INTEGER NOT NULL DEFAULT 0,
		mtime INTEGER NOT NULL DEFAULT 0, pinyin TEXT NOT NULL DEFAULT '', initials TEXT NOT NULL DEFAULT '')`
	if _, err := s0.RawExec(old); err != nil {
		fail(err)
	}
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local).Unix()
	if _, err := s0.RawExec(
		"INSERT INTO entries(path,name,parent,is_dir,size,mtime) VALUES(?,?,?,?,?,?)",
		"/m/x.pdf", "x.pdf", "/m", 0, 1, t1,
	); err != nil {
		fail(err)
	}
	if _, err := s0.RawExec(
		"INSERT INTO entries(path,name,parent,is_dir,size,mtime) VALUES(?,?,?,?,?,?)",
		"/m", "m", "/", 1, 0, t1,
	); err != nil {
		fail(err)
	}
	_ = s0.Close()

	// 重新打开：走迁移路径
	s1 := sqlite.New()
	if err := s1.Open(dbPath); err != nil {
		t.Fatalf("迁移后 Open 失败: %v", err)
	}
	t.Cleanup(func() { _ = s1.Close() })
	q, _ := query.Parse("")
	fc, err := s1.Facets(q, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Kinds["doc"] != 1 || fc.Kinds["dir"] != 1 {
		t.Errorf("迁移回填异常，期望 doc=1/dir=1 实际 doc=%d dir=%d", fc.Kinds["doc"], fc.Kinds["dir"])
	}
	res := search(t, s1, "", func(q *query.Query) { q.Kind = "doc" })
	if res.Total != 1 {
		t.Errorf("迁移后 kind=doc 应命中 x.pdf，实际 %d", res.Total)
	}
}

// TestCompactMigrationFromV05 还原真实 v0.5 老库（entries 带 parent + 自包含 fts(name,path)），
// 重新 Open 应自动紧凑化：去 parent 列、换外部内容 FTS、数据与检索语义不丢。
func TestCompactMigrationFromV05(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v05.db")
	s0 := sqlite.New()
	if err := s0.Open(dbPath); err != nil {
		t.Fatal(err)
	}
	fail := func(err error) { _ = s0.Close(); t.Fatal(err) }
	// DROP TABLE entries 会连带摘掉其上的触发器
	for _, q := range []string{
		"DROP TABLE entries",
		"DROP TABLE fts",
		`CREATE TABLE entries (
			id INTEGER PRIMARY KEY, path TEXT NOT NULL UNIQUE, name TEXT NOT NULL,
			parent TEXT NOT NULL, is_dir INTEGER NOT NULL, size INTEGER NOT NULL DEFAULT 0,
			mtime INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL DEFAULT '',
			pinyin TEXT NOT NULL DEFAULT '', initials TEXT NOT NULL DEFAULT '')`,
		"CREATE INDEX idx_entries_parent ON entries(parent)",
		"CREATE INDEX idx_entries_mtime ON entries(is_dir, mtime)",
		"CREATE INDEX idx_entries_kind ON entries(kind)",
		"CREATE VIRTUAL TABLE fts USING fts5(name, path, tokenize='trigram')",
	} {
		if _, err := s0.RawExec(q); err != nil {
			fail(err)
		}
	}
	sep := string(filepath.Separator)
	root := sep + "vol1"
	docs := root + sep + "docs"
	sub := docs + sep + "sub"
	t1 := time.Date(2025, 1, 2, 10, 0, 0, 0, time.Local).Unix()
	rows := []struct {
		path, name, parent string
		isDir              int
		size               int64
	}{
		{root, "vol1", sep, 1, 0},
		{docs, "docs", root, 1, 0},
		{sub, "sub", docs, 1, 0},
		{docs + sep + "report.txt", "report.txt", docs, 0, 100},
		{sub + sep + "report_deep.txt", "report_deep.txt", sub, 0, 200},
		{docs + sep + "预算表.xlsx", "预算表.xlsx", docs, 0, 1024},
	}
	for _, r := range rows {
		rs, err := s0.RawExec(
			"INSERT INTO entries(path,name,parent,is_dir,size,mtime,kind) VALUES(?,?,?,?,?,?,?)",
			r.path, r.name, r.parent, r.isDir, r.size, t1, model.KindOf(r.name, r.isDir == 1),
		)
		if err != nil {
			fail(err)
		}
		id, err := rs.LastInsertId()
		if err != nil {
			fail(err)
		}
		if _, err := s0.RawExec("INSERT INTO fts(rowid,name,path) VALUES(?,?,?)", id, r.name, r.path); err != nil {
			fail(err)
		}
	}
	if err := s0.Close(); err != nil {
		t.Fatal(err)
	}

	s1 := sqlite.New()
	if err := s1.Open(dbPath); err != nil {
		t.Fatalf("紧凑化迁移后 Open 失败: %v", err)
	}
	t.Cleanup(func() { _ = s1.Close() })

	// parent 列应已消失
	if _, err := s1.RawExec("SELECT parent FROM entries LIMIT 1"); err == nil {
		t.Errorf("迁移后 parent 列应已删除")
	}
	// 外部内容表与 entries 必须完全一致
	if _, err := s1.RawExec("INSERT INTO fts(fts) VALUES('integrity-check')"); err != nil {
		t.Errorf("FTS 与 entries 不一致: %v", err)
	}
	files, dirs, err := s1.Count()
	if err != nil {
		t.Fatal(err)
	}
	if files != 3 || dirs != 3 {
		t.Errorf("迁移后 Count 期望 3/3，实际 %d/%d", files, dirs)
	}
	expectTotal(t, s1, "report", 2)
	expectTotal(t, s1, "预算", 1)
	expectTotal(t, s1, "path:docs", 5) // docs 自身 + sub + 3 个文件
	expectTotal(t, s1, "parent:"+docs, 3)
	expectTotal(t, s1, "parent:"+sub, 1)

	// 迁移后写路径仍正常（触发器接管 FTS 同步）
	newP := docs + sep + "freshname.txt"
	if err := s1.Apply([]model.Change{up(newP, false, 7, time.Now())}); err != nil {
		t.Fatalf("迁移后写入失败: %v", err)
	}
	expectTotal(t, s1, "freshname", 1)
	if err := s1.Apply([]model.Change{{Op: model.OpRemove, Path: newP}}); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s1, "freshname", 0)
	if _, err := s1.RawExec("INSERT INTO fts(fts) VALUES('integrity-check')"); err != nil {
		t.Errorf("增删后 FTS 失同步: %v", err)
	}
}

// TestParentSemantics 校验去 parent 列后 parent: 的等价性：
// 根目录、尾分隔符容错、中文目录、只命中直接子级、取反。
func TestParentSemantics(t *testing.T) {
	s := openStore(t)
	sep := string(filepath.Separator)
	root := sep + "vol1"
	cn := root + sep + "文档"
	deep := cn + sep + "子目录"
	now := time.Now()
	batch := []model.Change{
		up(root, true, 0, now),
		up(cn, true, 0, now),
		up(deep, true, 0, now),
		up(root+sep+"a.txt", false, 1, now),
		up(cn+sep+"报告.txt", false, 2, now),
		up(deep+sep+"b.txt", false, 3, now),
	}
	if err := s.Apply(batch); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	expectTotal(t, s, "parent:"+root, 2) // a.txt + 文档
	expectTotal(t, s, "parent:"+cn, 2)   // 报告.txt + 子目录
	if filepath.Separator == '/' {
		expectTotal(t, s, "parent:"+cn+sep, 2) // 尾分隔符容错
		expectTotal(t, s, "parent:"+sep, 1)    // 根下只有 vol1
	}
	// Windows 下 "\" 结尾会被解析器当转义前缀拒绝，故根目录/尾分隔符两例仅在 '/' 平台跑
	expectTotal(t, s, "parent:"+deep, 1)    // 仅 b.txt，不含孙级
	expectTotal(t, s, "!parent:"+cn, 4)     // 全集 6 - 2
	expectTotal(t, s, "parent:"+cn+"z", 0)  // 不存在的目录
	expectTotal(t, s, "file parent:"+cn, 1) // 叠加类型限定
}

// TestTrigramPrefiltersPreserveSemantics 覆盖 ext:/长固定片段通配的 trigram 前置收敛：
// LIKE 仍负责最终判定，因此大小写、目录名后缀、伪后缀和混合长短扩展名均不得改变语义。
func TestTrigramPrefiltersPreserveSemantics(t *testing.T) {
	s := openStore(t)
	root := string(filepath.Separator) + "pref"
	now := time.Now()
	batch := []model.Change{
		up(root, true, 0, now),
		up(filepath.Join(root, "REPORT_0001.PDF"), false, 1, now),
		up(filepath.Join(root, "report_0002.pdf"), false, 2, now),
		up(filepath.Join(root, "report_0003.pdf.tmp"), false, 3, now),
		up(filepath.Join(root, "folder.PDF"), true, 0, now),
		up(filepath.Join(root, "single.7"), false, 4, now),
	}
	if err := s.Apply(batch); err != nil {
		t.Fatal(err)
	}
	expectTotal(t, s, "ext:pdf", 3)       // 两文件 + 名为 folder.PDF 的目录
	expectTotal(t, s, "file ext:pdf", 2)  // 不命中 .pdf.tmp
	expectTotal(t, s, "*report_000?*", 3) // 固定片段先走 FTS，大小写语义不变
	expectTotal(t, s, "ext:pdf;7", 4)     // 含短扩展名时整组回退 LIKE
	expectTotal(t, s, "ext:7", 1)         // 单字符扩展名低于 trigram 下界
	expectTotal(t, s, "!ext:pdf", 3)      // 负向条件不做正向 FTS 收敛
	if _, err := s.RawExec("INSERT INTO fts(fts) VALUES('integrity-check')"); err != nil {
		t.Errorf("FTS integrity-check: %v", err)
	}
}

func TestSearchSkipTotal(t *testing.T) {
	s := openStore(t)
	_, _ = seedFixture(t, s)
	q, err := query.Parse("report")
	if err != nil {
		t.Fatal(err)
	}
	q.Limit, q.Offset, q.SkipTotal = 1, 1, true
	res, err := s.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != -1 || len(res.Items) != 1 || res.Items[0].Name != "report2.txt" {
		t.Errorf("SkipTotal 应省略总数但保持分页结果：total=%d items=%+v", res.Total, res.Items)
	}
}
