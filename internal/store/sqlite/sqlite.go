// Package sqlite 是 store.Store 的 v0.0 实现：SQLite + FTS5 trigram。
// 结构见同目录 schema.sql。替换索引引擎时只需实现 internal/store 接口另起包。
package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动，注册 "sqlite"；CGO_ENABLED=0 可交叉编译

	"fnsearch/internal/model"
	"fnsearch/internal/query"
	"fnsearch/internal/store"
)

var _ store.Store = (*SQLite)(nil)

//go:embed schema.sql
var schemaSQL string

type SQLite struct {
	db *sql.DB
	// Logf 可选日志钩子（main 注入 log.Printf）；紧凑化迁移等耗时操作用它输出进度。
	Logf func(format string, args ...any)
}

func New() *SQLite { return &SQLite{} }

func (s *SQLite) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// RawExec 底层执行入口，仅供测试模拟旧版库结构。
func (s *SQLite) RawExec(q string, args ...any) (sql.Result, error) { return s.db.Exec(q, args...) }

func (s *SQLite) Open(path string) error {
	db, err := sql.Open("sqlite", path) // modernc 纯 Go 驱动；CGO_ENABLED=0 可交叉编译
	if err != nil {
		return err
	}
	for _, p := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return err
		}
	}
	var jm string
	if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&jm); err != nil { // 该 PRAGMA 有返回行
		db.Close()
		return err
	}
	if err := db.Ping(); err != nil { // 驱动惰性初始化前移
		db.Close()
		return err
	}
	if err := s.migrateKind(db); err != nil { // v0.1：老库补 kind 列并回填
		db.Close()
		return err
	}
	compacted, err := s.migrateCompact(db) // v0.6：去 parent 冗余 + 换外部内容 FTS
	if err != nil {
		db.Close()
		return err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return fmt.Errorf("建表失败: %w", err)
	}
	if compacted {
		// 老库结构已变：按 entries 现值重灌 FTS，再 VACUUM 回收空页（否则文件不会变小）。
		// 一次性成本：百万行实测约 15s，千万行推算数分钟；期间尚未监听端口，故输出进度日志。
		s.logf("[store] 旧库紧凑化迁移中（去冗余字段 + 重建全文索引 + 压缩），文件多时可能耗时数分钟…")
		t0 := time.Now()
		if _, err := db.Exec("INSERT INTO fts(fts) VALUES('rebuild')"); err != nil {
			db.Close()
			return fmt.Errorf("重建全文索引失败: %w", err)
		}
		if _, err := db.Exec("VACUUM"); err != nil {
			db.Close()
			return fmt.Errorf("压缩索引库失败: %w", err)
		}
		s.logf("[store] 紧凑化迁移完成，耗时 %s", time.Since(t0).Round(time.Second))
	}
	s.db = db
	return nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- 写路径 ----

// txWriter 在一个事务内按需缓存预编译语句。
// 扫描批量写会重复执行少数几条 SQL；复用 stmt 可省去每行重复解析/准备，且小批次只准备实际用到的语句。
type txWriter struct {
	tx    *sql.Tx
	stmts map[string]*sql.Stmt
}

func newTxWriter(tx *sql.Tx) *txWriter {
	return &txWriter{tx: tx, stmts: make(map[string]*sql.Stmt)}
}

func (w *txWriter) stmt(q string) (*sql.Stmt, error) {
	if st, ok := w.stmts[q]; ok {
		return st, nil
	}
	st, err := w.tx.Prepare(q)
	if err != nil {
		return nil, err
	}
	w.stmts[q] = st
	return st, nil
}

func (w *txWriter) exec(q string, args ...any) (sql.Result, error) {
	st, err := w.stmt(q)
	if err != nil {
		return nil, err
	}
	return st.Exec(args...)
}

func (w *txWriter) queryRow(q string, args ...any) (*sql.Row, error) {
	st, err := w.stmt(q)
	if err != nil {
		return nil, err
	}
	return st.QueryRow(args...), nil
}

func (w *txWriter) query(q string, args ...any) (*sql.Rows, error) {
	st, err := w.stmt(q)
	if err != nil {
		return nil, err
	}
	return st.Query(args...)
}

func (w *txWriter) close() error {
	var first error
	for _, st := range w.stmts {
		if err := st.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// withTxWriter 在单事务中运行 fn，并确保语句先于 Commit/Rollback 关闭。
func (s *SQLite) withTxWriter(fn func(*txWriter) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	w := newTxWriter(tx)
	if err := fn(w); err != nil {
		_ = w.close()
		_ = tx.Rollback()
		return err
	}
	if err := w.close(); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Apply 落一批事件（单事务）。OpRemove 命中目录时级联删除子树。
func (s *SQLite) Apply(batch []model.Change) error {
	if len(batch) == 0 {
		return nil
	}
	return s.withTxWriter(func(w *txWriter) error {
		for _, ch := range batch {
			var err error
			switch ch.Op {
			case model.OpUpsert:
				err = w.upsertEntry(ch.ToEntry())
			case model.OpRemove:
				_, err = w.removeWithin(ch.Path)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// upsertEntry 先查旧行：不存在则 INSERT entries + INSERT fts；存在则仅更新变化字段，
// 完全相同直接返回（避免每次重启的启动全量重写全库），仅当 name 真变了才摘旧插新。
// v0.6：fts 是外部内容表（content=entries），同步手工维护而非触发器——
// 20 万行 A/B 实测触发器 7.2k 行/秒、手工 49k 行/秒，纯 Go 驱动下触发器开销约 6 倍。
// 外部内容表删除必须用 INSERT INTO fts(fts,rowid,name) VALUES('delete',?,?) 并带原索引值。
func (w *txWriter) upsertEntry(e model.Entry) error {
	kind := model.KindOf(e.Name, e.IsDir)
	isDir := b2i(e.IsDir)
	var id int64
	var oldName, oldKind string
	var oldIsDir int
	var oldSize, oldMtime int64
	row, err := w.queryRow("SELECT id, name, is_dir, size, mtime, kind FROM entries WHERE path=?", e.Path)
	if err != nil {
		return err
	}
	err = row.Scan(&id, &oldName, &oldIsDir, &oldSize, &oldMtime, &oldKind)
	if errors.Is(err, sql.ErrNoRows) {
		rs, ierr := w.exec(
			"INSERT INTO entries(path,name,is_dir,size,mtime,kind) VALUES(?,?,?,?,?,?)",
			e.Path, e.Name, b2i(e.IsDir), e.Size, e.Mtime, kind,
		)
		if ierr != nil {
			return ierr
		}
		newID, ierr := rs.LastInsertId()
		if ierr != nil {
			return ierr
		}
		_, ierr = w.exec("INSERT INTO fts(rowid,name) VALUES(?,?)", newID, e.Name)
		return ierr
	}
	if err != nil {
		return err
	}
	if oldName == e.Name && oldIsDir == isDir && oldSize == e.Size && oldMtime == e.Mtime && oldKind == kind {
		return nil // 完全未变：启动全量/实时重复事件零写入
	}
	if _, err := w.exec(
		"UPDATE entries SET name=?, is_dir=?, size=?, mtime=?, kind=? WHERE path=?",
		e.Name, isDir, e.Size, e.Mtime, kind, e.Path,
	); err != nil {
		return err
	}
	if oldName == e.Name {
		return nil // 名字未变：索引无需改动
	}
	if _, err := w.exec("INSERT INTO fts(fts,rowid,name) VALUES('delete',?,?)", id, oldName); err != nil {
		return err
	}
	_, err = w.exec("INSERT INTO fts(rowid,name) VALUES(?,?)", id, e.Name)
	return err
}

// removeWithin 删除 path 自身及其子树，返回删除行数。
// 子树匹配用 LIKE 前缀 + ESCAPE '\'：前缀以路径分隔符结尾，不会误伤同名前缀目录。
// DELETE…RETURNING 一次取回被删行的 id+name，避免逐行 DELETE；语句结束后按原索引值同步 FTS。
func (w *txWriter) removeWithin(path string) (int, error) {
	pat := escLike(path+string(os.PathSeparator)) + "%"
	rs, err := w.query(
		"DELETE FROM entries WHERE path = ? OR path LIKE ? ESCAPE '\\' RETURNING id, name",
		path, pat,
	)

	if err != nil {
		return 0, err
	}
	type victim struct {
		id   int64
		name string
	}
	var vs []victim
	for rs.Next() {
		var v victim
		if err := rs.Scan(&v.id, &v.name); err != nil {
			rs.Close()
			return 0, err
		}
		vs = append(vs, v)
	}
	rsErr := rs.Err()
	rs.Close()
	if rsErr != nil {
		return 0, rsErr
	}
	n := 0
	for _, v := range vs {
		if _, err := w.exec("INSERT INTO fts(fts,rowid,name) VALUES('delete',?,?)", v.id, v.name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- 对账 ----

func (s *SQLite) Reconcile(fresh []model.Entry) (store.ReconcileSummary, error) {
	sum := store.ReconcileSummary{Scanned: len(fresh)}
	type row struct {
		isDir       bool
		size, mtime int64
	}
	cur := make(map[string]row, len(fresh))
	rs, err := s.db.Query("SELECT path, is_dir, size, mtime FROM entries")
	if err != nil {
		return sum, err
	}
	for rs.Next() {
		var p string
		var d int
		var sz, mt int64
		if err := rs.Scan(&p, &d, &sz, &mt); err != nil {
			rs.Close()
			return sum, err
		}
		cur[p] = row{d != 0, sz, mt}
	}
	rsErr := rs.Err()
	rs.Close()
	if rsErr != nil {
		return sum, rsErr
	}

	err = s.withTxWriter(func(w *txWriter) error {
		// 先落差异：新增或字段变化的行
		for _, e := range fresh {
			old, ok := cur[e.Path]
			delete(cur, e.Path) // 剩下的即陈旧行
			if ok && old.isDir == e.IsDir && old.size == e.Size && old.mtime == e.Mtime {
				continue
			}
			if err := w.upsertEntry(e); err != nil {
				return err
			}
			sum.Upserted++
			if ok {
				sum.Changed++
			} else {
				sum.Added++
			}
		}
		// 再删陈旧行（含子树）
		for p := range cur {
			n, err := w.removeWithin(p)
			if err != nil {
				return err
			}
			sum.Deleted += n
		}
		return nil
	})
	return sum, err
}

// ---- 读路径 ----

func (s *SQLite) Search(q *query.Query) (store.Result, error) {
	if q == nil {
		return store.Result{}, fmt.Errorf("nil query")
	}
	cb := s.buildConds(q, q.Kind, q.MT, time.Now())
	regexes := cb.regexes

	lim := q.Limit
	if lim <= 0 {
		lim = 100
	}
	if lim > 1000 {
		lim = 1000
	}
	off := q.Offset
	if off < 0 {
		off = 0
	}

	from, where, whereArgs := fromWhere(cb)

	items := []model.Entry{}
	var total int64

	if len(regexes) == 0 {
		// 常规路径：首页 SQL 端 count + LIMIT/OFFSET；加载更多可跳过已知总数的重复全量计数。
		if q.SkipTotal {
			total = -1
		} else if err := s.db.QueryRow("SELECT count(*) "+from+" WHERE "+where, whereArgs...).Scan(&total); err != nil {
			return store.Result{}, err
		}
		sArgs := append(append([]any{}, whereArgs...), lim, off)
		rs, err := s.db.Query(
			"SELECT e.path, e.name, e.is_dir, e.size, e.mtime "+from+" WHERE "+where+
				orderFor(q.Sort)+" LIMIT ? OFFSET ?",
			sArgs...,
		)
		if err != nil {
			return store.Result{}, err
		}
		for rs.Next() {
			e, serr := scanEntry(rs)
			if serr != nil {
				rs.Close()
				return store.Result{}, serr
			}
			items = append(items, e)
		}
		rsErr := rs.Err()
		rs.Close()
		if rsErr != nil {
			return store.Result{}, rsErr
		}
	} else {
		// regex 为后置过滤：先按其余条件收敛（不设 LIMIT），Go 侧过滤后再分页
		const maxPost = 200000
		var res []*regexp.Regexp
		for _, rx := range regexes {
			re, cerr := regexp.Compile(rx)
			if cerr != nil {
				return store.Result{}, cerr
			}
			res = append(res, re)
		}
		rs, err := s.db.Query(
			"SELECT e.path, e.name, e.is_dir, e.size, e.mtime "+from+" WHERE "+where+orderFor(q.Sort),
			whereArgs...,
		)
		if err != nil {
			return store.Result{}, err
		}
		filtered := make([]model.Entry, 0, 1024)
		for rs.Next() {
			e, serr := scanEntry(rs)
			if serr != nil {
				rs.Close()
				return store.Result{}, serr
			}
			if len(filtered) >= maxPost {
				rs.Close()
				return store.Result{}, fmt.Errorf("regex 后置候选超上限 %d，请与其它条件联用（如 path:/vol1）", maxPost)
			}
			filtered = append(filtered, e)
		}
		rsErr := rs.Err()
		rs.Close()
		if rsErr != nil {
			return store.Result{}, rsErr
		}
		kept := filtered[:0]
		for _, e := range filtered {
			okAll := true
			for _, re := range res {
				if !re.MatchString(e.Name) {
					okAll = false
					break
				}
			}
			if okAll {
				kept = append(kept, e)
			}
		}
		total = int64(len(kept))
		if off < len(kept) {
			end := off + lim
			if end > len(kept) {
				end = len(kept)
			}
			items = kept[off:end]
		}
	}
	return store.Result{Total: total, Items: items}, nil
}

func scanEntry(rs *sql.Rows) (model.Entry, error) {
	var e model.Entry
	var d int
	if err := rs.Scan(&e.Path, &e.Name, &d, &e.Size, &e.Mtime); err != nil {
		return e, err
	}
	e.IsDir = d != 0
	e.Parent = filepath.Dir(e.Path) // v0.6：parent 不入库，由 path 派生
	return e, nil
}

func sizeCond(n query.Node) (string, []any) {
	switch n.SizeOp {
	case "..":
		return "e.size BETWEEN ? AND ?", []any{n.SizeLo, n.SizeHi}
	case ">":
		return "e.size > ?", []any{n.SizeLo}
	case ">=":
		return "e.size >= ?", []any{n.SizeLo}
	case "<":
		return "e.size < ?", []any{n.SizeHi}
	case "<=":
		return "e.size <= ?", []any{n.SizeHi}
	default:
		return "e.size = ?", []any{n.SizeLo}
	}
}

func dateCond(n query.Node) (string, []any) {
	switch n.DateOp {
	case "..":
		return "e.mtime BETWEEN ? AND ?", []any{n.DateLo, n.DateHi}
	case ">":
		return "e.mtime > ?", []any{n.DateLo}
	case ">=":
		return "e.mtime >= ?", []any{n.DateLo}
	case "<":
		return "e.mtime < ?", []any{n.DateHi}
	case "<=":
		return "e.mtime <= ?", []any{n.DateHi}
	default:
		return "e.mtime = ?", []any{n.DateLo}
	}
}

func orderFor(so query.Sort) string {
	switch so {
	case query.SortNameDesc:
		return " ORDER BY e.name DESC, e.path"
	case query.SortPathAsc:
		return " ORDER BY e.path"
	case query.SortSizeAsc:
		return " ORDER BY e.size, e.path"
	case query.SortSizeDesc:
		return " ORDER BY e.size DESC, e.path"
	case query.SortMtimeAsc:
		return " ORDER BY e.mtime, e.path"
	case query.SortMtimeDesc:
		return " ORDER BY e.mtime DESC, e.path"
	default:
		return " ORDER BY e.name, e.path"
	}
}

// ---- 侧栏 Facets 计数（v0.1） ----

// Facets：Kinds 在「基条件 + 时间窗 mt」上分组，Times 在「基条件 + 类型 kind」上分组，
// 各组均不含自身维度的当前选择（Listary 语义：切组内选项时其余选项计数仍可见）。
// 限制：regex: 条件只影响 Search（Go 侧后置过滤），不参与本计数。
func (s *SQLite) Facets(q *query.Query, kind, mt string) (store.Facets, error) {
	if q == nil {
		return store.Facets{}, fmt.Errorf("nil query")
	}
	now := time.Now()
	out := store.Facets{
		Kinds: map[string]int64{"dir": 0, "doc": 0, "img": 0, "vid": 0, "aud": 0, "arc": 0, "oth": 0},
		Times: map[string]int64{"today": 0, "d7": 0, "d30": 0, "older": 0},
	}
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	w7 := now.Add(-7 * 24 * time.Hour).Unix()
	w30 := now.Add(-30 * 24 * time.Hour).Unix()

	// 已能由 trigram 收敛且未选侧栏时，Kinds 与 Times 输入集相同：按 kind 分组一次，
	// 同时累计四个时间桶，省掉第二遍 FTS。全库/LIKE 大候选下聚合成本更高，保持原两查询路径。
	if kind == "" && mt == "" {
		base := s.buildConds(q, "", "", now)
		if len(base.fts) > 0 {
			from, where, args := fromWhere(base)
			fArgs := append([]any{dayStart, w7, w30, w30}, args...)
			rs, err := s.db.Query(
				"SELECT e.kind, COUNT(*),"+
					"COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+
					"COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+
					"COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+
					"COALESCE(SUM(CASE WHEN e.mtime < ? THEN 1 ELSE 0 END),0)"+
					" "+from+" WHERE "+where+" GROUP BY e.kind",
				fArgs...,
			)
			if err != nil {
				return store.Facets{}, err
			}
			for rs.Next() {
				var k string
				var c, today, d7, d30, older int64
				if err := rs.Scan(&k, &c, &today, &d7, &d30, &older); err != nil {
					rs.Close()
					return store.Facets{}, err
				}
				if _, ok := out.Kinds[k]; !ok {
					k = "oth"
				}
				out.Kinds[k] += c
				out.Times["today"] += today
				out.Times["d7"] += d7
				out.Times["d30"] += d30
				out.Times["older"] += older
			}
			rsErr := rs.Err()
			rs.Close()
			if rsErr != nil {
				return store.Facets{}, rsErr
			}
			return out, nil
		}
	}

	// 类型组计数：基条件 + 时间窗，不含当前类型
	from, where, args := fromWhere(s.buildConds(q, "", mt, now))
	rs, err := s.db.Query("SELECT e.kind, COUNT(*) "+from+" WHERE "+where+" GROUP BY e.kind", args...)
	if err != nil {
		return store.Facets{}, err
	}
	for rs.Next() {
		var k string
		var c int64
		if err := rs.Scan(&k, &c); err != nil {
			rs.Close()
			return store.Facets{}, err
		}
		if _, ok := out.Kinds[k]; !ok {
			k = "oth" // 老库未回填的空值兜底
		}
		out.Kinds[k] += c
	}
	rsErr := rs.Err()
	rs.Close()
	if rsErr != nil {
		return store.Facets{}, rsErr
	}

	// 时间组计数：基条件 + 当前类型（today/7d/30d 为累计窗口，older 为 30 天前）
	from, where, args = fromWhere(s.buildConds(q, kind, "", now))
	tArgs := append([]any{dayStart, w7, w30, w30}, args...)
	var tToday, tD7, tD30, tOlder int64
	err = s.db.QueryRow(
		"SELECT COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+ // today
			"COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+ // 7d（累计）
			"COALESCE(SUM(CASE WHEN e.mtime >= ? THEN 1 ELSE 0 END),0),"+ // 30d（累计）
			"COALESCE(SUM(CASE WHEN e.mtime < ? THEN 1 ELSE 0 END),0)"+ // older
			" "+from+" WHERE "+where,
		tArgs...,
	).Scan(&tToday, &tD7, &tD30, &tOlder)
	if err != nil {
		return store.Facets{}, err
	}
	out.Times["today"], out.Times["d7"], out.Times["d30"], out.Times["older"] = tToday, tD7, tD30, tOlder
	return out, nil
}

// ---- 条件构建（Search / Facets 共用） ----

type condBuilder struct {
	fts     []string // 走 trigram 的正向条件；负向一律 LIKE，保证表达式合法
	conds   []string // entries 侧条件
	args    []any    // 对应参数
	regexes []string
}

func (b *condBuilder) add(cond string, a ...any) {
	b.conds = append(b.conds, cond)
	b.args = append(b.args, a...)
}

// buildConds 把 q 的全部条件转成 SQL 片段；kind/mt 为侧栏筛选（可空）。
func (s *SQLite) buildConds(q *query.Query, kind, mt string, now time.Time) *condBuilder {
	b := &condBuilder{}
	for _, n := range q.Nodes {
		switch n.Kind {
		case query.KindTerm:
			switch {
			case n.HasWildcard():
				// 通配仍由 LIKE 保证完整语义；若其中有 ≥3 字的连续固定片段，
				// 先走 name trigram 收敛候选，避免 report* / *report_0001* 这类查询全扫。
				if lit := longestLiteral(n.Text); !n.Negate && utf8.RuneCountInString(lit) >= 3 {
					b.fts = append(b.fts, ftsPart("name", lit))
				}
				b.add(neg(n.Negate, "e.name LIKE ? ESCAPE '\\'"), globToLike(n.Text))
			case !n.Negate && utf8.RuneCountInString(n.Text) >= 3:
				b.fts = append(b.fts, ftsPart("name", n.Text))
			default: // 1-2 字符（trigram 下界不命中）或负向：LIKE 兜底
				b.add(neg(n.Negate, "e.name LIKE ? ESCAPE '\\'"), "%"+escLike(n.Text)+"%")
			}
		case query.KindPath:
			// v0.6：fts 只索引 name，path 子串一律 LIKE 全扫（语义不变，代价是变慢）
			b.add(neg(n.Negate, "e.path LIKE ? ESCAPE '\\'"), "%"+escLike(n.Text)+"%")
		case query.KindExt:
			var ors []string
			var oargs []any
			var ftsOrs []string
			for _, x := range strings.Split(n.Text, ";") {
				x = strings.TrimSpace(x)
				if x == "" {
					continue
				}
				ors = append(ors, "lower(e.name) LIKE ? ESCAPE '\\'")
				oargs = append(oargs, "%."+escLike(x))
				// .扩展名是后缀匹配的必要子串；所有扩展名都达到 trigram 下界时，
				// 可用 OR 组先收敛，再由 LIKE 验证真正的后缀，目录与大小写语义均不变。
				if lit := "." + x; utf8.RuneCountInString(lit) >= 3 {
					ftsOrs = append(ftsOrs, ftsPart("name", lit))
				}
			}
			if len(ors) > 0 {
				if !n.Negate && len(ftsOrs) == len(ors) {
					b.fts = append(b.fts, "("+strings.Join(ftsOrs, " OR ")+")")
				}
				b.add(neg(n.Negate, "("+strings.Join(ors, " OR ")+")"), oargs...)
			}
		case query.KindParent:
			c, a := parentCond(n.Text)
			b.add(neg(n.Negate, c), a...)
		case query.KindSize:
			c, a := sizeCond(n)
			b.add(neg(n.Negate, c), a...)
		case query.KindDate:
			c, a := dateCond(n)
			b.add(neg(n.Negate, c), a...)
		case query.KindRegex:
			b.regexes = append(b.regexes, n.Text)
		}
	}
	switch q.Type {
	case query.TypeFiles:
		b.add("e.is_dir = 0")
	case query.TypeFolders:
		b.add("e.is_dir = 1")
	}
	if c, a := kindCond(kind); c != "" {
		b.add(c, a...)
	}
	if c, a := mtCond(mt, now); c != "" {
		b.add(c, a...)
	}
	return b
}

// fromWhere 拼出 FROM/WHERE 与绑定参数（顺序与占位符一致）。
func fromWhere(b *condBuilder) (from, where string, whereArgs []any) {
	if len(b.fts) > 0 {
		// SQLite 的 JOIN 可自由换序；size/mtime 等条件会让它误选 entries 为外层，
		// 导致逐行调用 FTS MATCH。CROSS JOIN 固定先扫描已收敛的 FTS，再按 rowid 回表。
		from = "FROM fts CROSS JOIN entries e ON e.id = fts.rowid"
		where = "fts MATCH ?"
		whereArgs = append(whereArgs, strings.Join(b.fts, " AND "))
	} else {
		from = "FROM entries e"
		where = "1=1"
	}
	if len(b.conds) > 0 {
		where += " AND " + strings.Join(b.conds, " AND ")
		whereArgs = append(whereArgs, b.args...)
	}
	return from, where, whereArgs
}

// parentCond v0.6：parent 列已去除，用「path 前缀范围扫 + 直接子级过滤」等价实现。
// 范围 [prefix, upper) 能命中 path 唯一索引；不用 LIKE 前缀是因为默认 LIKE 对 ASCII
// 大小写不敏感，无法走索引。upper = prefix 末字节 +1（'/'→'0'、'\'→']'）。
// 直接子级 = prefix 之后的剩余部分不含分隔符。length/substr 全部在 SQL 内按字符算，
// 避免 Go 字节数与 SQL 字符数在中文路径上错位。
func parentCond(text string) (string, []any) {
	sep := string(os.PathSeparator)
	p := strings.TrimRight(text, sep)
	prefix := p + sep
	if p == "" {
		prefix = sep // 根目录：直接子项形如 "/xxx"
	}
	upper := prefix[:len(prefix)-1] + string(prefix[len(prefix)-1]+1)
	return "(e.path >= ? AND e.path < ? AND instr(substr(e.path, length(?) + 1), ?) = 0)",
		[]any{prefix, upper, prefix, sep}
}

// kindCond 侧栏类型：dir 复用 is_dir，其余走 kind 列。
func kindCond(kind string) (string, []any) {
	switch kind {
	case "dir":
		return "e.is_dir = 1", nil
	case "doc", "img", "vid", "aud", "arc", "oth":
		return "e.kind = ?", []any{kind}
	}
	return "", nil
}

// mtCond 侧栏时间窗；older = 严格早于 30 天前。
func mtCond(mt string, now time.Time) (string, []any) {
	switch mt {
	case "today":
		return "e.mtime >= ?", []any{time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()}
	case "7d":
		return "e.mtime >= ?", []any{now.Add(-7 * 24 * time.Hour).Unix()}
	case "30d":
		return "e.mtime >= ?", []any{now.Add(-30 * 24 * time.Hour).Unix()}
	case "older":
		return "e.mtime < ?", []any{now.Add(-30 * 24 * time.Hour).Unix()}
	}
	return "", nil
}

// migrateKind v0.1 迁移：老库给 entries 补 kind 列并回填（新库由 schema.sql 直接建）。
// 必须在 schemaSQL 之前执行——老库无 kind 列时 idx_entries_kind 会建失败。
func (s *SQLite) migrateKind(db *sql.DB) error {
	var tbl int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='entries'").Scan(&tbl); err != nil {
		return err
	}
	if tbl == 0 {
		return nil // 全新库：schema.sql 建表即含 kind
	}
	rs, err := db.Query("PRAGMA table_info(entries)")
	if err != nil {
		return err
	}
	hasKind := false
	for rs.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rs.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			rs.Close()
			return err
		}
		if name == "kind" {
			hasKind = true
		}
	}
	rsErr := rs.Err()
	rs.Close()
	if rsErr != nil || hasKind {
		return rsErr
	}
	if _, err := db.Exec("ALTER TABLE entries ADD COLUMN kind TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("补 kind 列失败: %w", err)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	rows, err := tx.Query("SELECT id, name, is_dir FROM entries")
	if err != nil {
		tx.Rollback()
		return err
	}
	type kr struct {
		id   int64
		name string
		isD  bool
	}
	ks := []kr{}
	for rows.Next() {
		var r kr
		var d int
		if err := rows.Scan(&r.id, &r.name, &d); err != nil {
			rows.Close()
			tx.Rollback()
			return err
		}
		r.isD = d != 0
		ks = append(ks, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		tx.Rollback()
		return err
	}
	for _, r := range ks {
		if _, err := tx.Exec("UPDATE entries SET kind=? WHERE id=?", model.KindOf(r.name, r.isD), r.id); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// migrateCompact v0.6 迁移：老库去掉 parent 列/索引，并把自包含 FTS(name,path)
// 换成外部内容 FTS(name)。返回是否发生结构变更，调用方据此 rebuild + VACUUM。
// 必须在 schemaSQL 之前执行：老 fts 带 path 列，与新结构不兼容。
func (s *SQLite) migrateCompact(db *sql.DB) (bool, error) {
	var tbl int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='entries'").Scan(&tbl); err != nil {
		return false, err
	}
	if tbl == 0 {
		return false, nil // 全新库：schema.sql 直接建紧凑结构
	}
	// 先摘掉引用 parent / fts 的触发器与索引，否则 DROP COLUMN 会被拒。
	// 触发器方案已废弃（开销约 6 倍），若库中残留则摘掉并强制重建索引。
	changed := false
	for _, tr := range []string{"entries_fts_ai", "entries_fts_ad", "entries_fts_au"} {
		var c int
		if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name=?", tr).Scan(&c); err != nil {
			return false, err
		}
		if c > 0 {
			changed = true
		}
		if _, err := db.Exec("DROP TRIGGER IF EXISTS " + tr); err != nil {
			return false, err
		}
	}
	if _, err := db.Exec("DROP INDEX IF EXISTS idx_entries_parent"); err != nil {
		return false, err
	}
	hasParent, err := hasColumn(db, "entries", "parent")
	if err != nil {
		return false, err
	}
	if hasParent {
		if _, err := db.Exec("ALTER TABLE entries DROP COLUMN parent"); err != nil {
			return false, fmt.Errorf("去 parent 列失败: %w", err)
		}
		changed = true
	}
	var ddl sql.NullString
	err = db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='fts'").Scan(&ddl)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// 老结构判据：含 path 列，或不是外部内容表（缺 content=）
	if ddl.Valid && (strings.Contains(ddl.String, "path") || !strings.Contains(ddl.String, "content")) {
		if _, err := db.Exec("DROP TABLE IF EXISTS fts"); err != nil {
			return false, fmt.Errorf("丢弃旧全文索引失败: %w", err)
		}
		changed = true
	}
	return changed, nil
}

// hasColumn 查表是否含某列（PRAGMA table_info）。
func hasColumn(db *sql.DB, table, col string) (bool, error) {
	rs, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rs.Close()
	for rs.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rs.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rs.Err()
}

// ftsPart 构造 FTS5 列过滤短语，如 name:"报告"。引号成对转义。
func ftsPart(col, text string) string {
	return col + `:"` + strings.ReplaceAll(text, `"`, `""`) + `"`
}

func neg(b bool, cond string) string {
	if b {
		return "NOT (" + cond + ")"
	}
	return cond
}

// longestLiteral 返回通配模式中最长的连续固定片段（* 与 ? 为分段点）。
func longestLiteral(glob string) string {
	best := ""
	for _, part := range strings.FieldsFunc(glob, func(r rune) bool { return r == '*' || r == '?' }) {
		if utf8.RuneCountInString(part) > utf8.RuneCountInString(best) {
			best = part
		}
	}
	return best
}

// globToLike：用户通配 * ? → SQL % _，其余 LIKE 元字符转义。
func globToLike(g string) string {
	var b strings.Builder
	for _, c := range g {
		switch c {
		case '*':
			b.WriteByte('%')
		case '?':
			b.WriteByte('_')
		case '%', '_', '\\':
			b.WriteString(`\` + string(c))
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// escLike 转义 LIKE 元字符（用于纯文本子串匹配的参数）。
func escLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ---- 计数 / meta ----

func (s *SQLite) Count() (files, dirs int64, err error) {
	rs, err := s.db.Query("SELECT is_dir, COUNT(*) FROM entries GROUP BY is_dir")
	if err != nil {
		return 0, 0, err
	}
	defer rs.Close()
	for rs.Next() {
		var d int
		var c int64
		if err := rs.Scan(&d, &c); err != nil {
			return 0, 0, err
		}
		if d == 1 {
			dirs = c
		} else {
			files = c
		}
	}
	return files, dirs, rs.Err()
}

func (s *SQLite) Meta(k string) (string, bool, error) {
	var v string
	err := s.db.QueryRow("SELECT v FROM meta WHERE k=?", k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (s *SQLite) SetMeta(k, v string) error {
	_, err := s.db.Exec(
		"INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v",
		k, v,
	)
	return err
}
