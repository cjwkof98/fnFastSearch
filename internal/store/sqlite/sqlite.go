// Package sqlite 是 store.Store 的 v1 实现：SQLite + FTS5 trigram。
// 结构见同目录 schema.sql。替换索引引擎时只需实现 internal/store 接口另起包。
package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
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
}

func New() *SQLite { return &SQLite{} }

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
	if err := s.migrateKind(db); err != nil { // v1.1：老库补 kind 列并回填
		db.Close()
		return err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return fmt.Errorf("建表失败: %w", err)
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

// Apply 落一批事件（单事务）。OpRemove 命中目录时级联删除子树。
func (s *SQLite) Apply(batch []model.Change) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, ch := range batch {
		switch ch.Op {
		case model.OpUpsert:
			err = s.upsertEntry(tx, ch.ToEntry())
		case model.OpRemove:
			_, err = s.removeWithin(tx, ch.Path)
		}
		if err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// upsertEntry: INSERT OR IGNORE 补行 → UPDATE 覆盖字段 → fts 行同删同插。
// fts 策略：自包含表按 rowid 对齐 entries.id，删/插均为普通行操作，无特殊命令。
// TODO(v1.1): 值未变化时跳过 fts churn；改为外部内容表省一半文本存储。
func (s *SQLite) upsertEntry(tx *sql.Tx, e model.Entry) error {
	if _, err := tx.Exec(
		"INSERT OR IGNORE INTO entries(path,name,parent,is_dir,size,mtime,kind) VALUES(?,?,?,?,?,?,?)",
		e.Path, e.Name, e.Parent, b2i(e.IsDir), e.Size, e.Mtime, model.KindOf(e.Name, e.IsDir),
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		"UPDATE entries SET name=?, parent=?, is_dir=?, size=?, mtime=?, kind=? WHERE path=?",
		e.Name, e.Parent, b2i(e.IsDir), e.Size, e.Mtime, model.KindOf(e.Name, e.IsDir), e.Path,
	); err != nil {
		return err
	}
	var id int64
	if err := tx.QueryRow("SELECT id FROM entries WHERE path=?", e.Path).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // 行在同批中先被删又写：跳过
		}
		return err
	}
	if _, err := tx.Exec("DELETE FROM fts WHERE rowid=?", id); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO fts(rowid, name, path) VALUES(?,?,?)", id, e.Name, e.Path)
	return err
}

// removeWithin 删除 path 自身及其子树（含 fts），返回删除行数。
// 子树匹配用 LIKE 前缀 + ESCAPE '\\'：前缀以路径分隔符结尾，不会误伤同名前缀目录。
func (s *SQLite) removeWithin(tx *sql.Tx, path string) (int, error) {
	pat := escLike(path+string(os.PathSeparator)) + "%"
	rs, err := tx.Query(
		"SELECT id FROM entries WHERE path = ? OR path LIKE ? ESCAPE '\\'",
		path, pat,
	)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rs.Next() {
		var id int64
		if err := rs.Scan(&id); err != nil {
			rs.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rsErr := rs.Err()
	rs.Close()
	if rsErr != nil {
		return 0, rsErr
	}
	n := 0
	for _, id := range ids {
		if _, err := tx.Exec("DELETE FROM entries WHERE id=?", id); err != nil {
			return n, err
		}
		if _, err := tx.Exec("DELETE FROM fts WHERE rowid=?", id); err != nil {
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

	tx, err := s.db.Begin()
	if err != nil {
		return sum, err
	}
	// 先落差异：新增或字段变化的行
	for _, e := range fresh {
		old, ok := cur[e.Path]
		delete(cur, e.Path) // 剩下的即陈旧行
		if ok && old.isDir == e.IsDir && old.size == e.Size && old.mtime == e.Mtime {
			continue
		}
		if err := s.upsertEntry(tx, e); err != nil {
			tx.Rollback()
			return sum, err
		}
		sum.Upserted++
	}
	// 再删陈旧行（含子树）
	for p := range cur {
		n, err := s.removeWithin(tx, p)
		if err != nil {
			tx.Rollback()
			return sum, err
		}
		sum.Deleted += n
	}
	if err := tx.Commit(); err != nil {
		return sum, err
	}
	return sum, nil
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
		// 常规路径：SQL 端 count + LIMIT/OFFSET
		if err := s.db.QueryRow("SELECT count(*) "+from+" WHERE "+where, whereArgs...).Scan(&total); err != nil {
			return store.Result{}, err
		}
		sArgs := append(append([]any{}, whereArgs...), lim, off)
		rs, err := s.db.Query(
			"SELECT e.path, e.name, e.parent, e.is_dir, e.size, e.mtime "+from+" WHERE "+where+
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
			"SELECT e.path, e.name, e.parent, e.is_dir, e.size, e.mtime "+from+" WHERE "+where+orderFor(q.Sort),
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
	if err := rs.Scan(&e.Path, &e.Name, &e.Parent, &d, &e.Size, &e.Mtime); err != nil {
		return e, err
	}
	e.IsDir = d != 0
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

// ---- 侧栏 Facets 计数（v1.1） ----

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
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	w7 := now.Add(-7 * 24 * time.Hour).Unix()
	w30 := now.Add(-30 * 24 * time.Hour).Unix()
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
				b.add(neg(n.Negate, "e.name LIKE ? ESCAPE '\\'"), globToLike(n.Text))
			case !n.Negate && utf8.RuneCountInString(n.Text) >= 3:
				b.fts = append(b.fts, ftsPart("name", n.Text))
			default: // 1-2 字符（trigram 下界不命中）或负向：LIKE 兜底
				b.add(neg(n.Negate, "e.name LIKE ? ESCAPE '\\'"), "%"+escLike(n.Text)+"%")
			}
		case query.KindPath:
			if !n.Negate && utf8.RuneCountInString(n.Text) >= 3 {
				b.fts = append(b.fts, ftsPart("path", n.Text))
			} else {
				b.add(neg(n.Negate, "e.path LIKE ? ESCAPE '\\'"), "%"+escLike(n.Text)+"%")
			}
		case query.KindExt:
			var ors []string
			var oargs []any
			for _, x := range strings.Split(n.Text, ";") {
				x = strings.TrimSpace(x)
				if x == "" {
					continue
				}
				ors = append(ors, "lower(e.name) LIKE ?")
				oargs = append(oargs, "%."+escLike(x))
			}
			if len(ors) > 0 {
				b.add(neg(n.Negate, "("+strings.Join(ors, " OR ")+")"), oargs...)
			}
		case query.KindParent:
			b.add(neg(n.Negate, "e.parent = ?"), n.Text)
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
		from = "FROM fts JOIN entries e ON e.id = fts.rowid"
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

// migrateKind v1.1 迁移：老库给 entries 补 kind 列并回填（新库由 schema.sql 直接建）。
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
