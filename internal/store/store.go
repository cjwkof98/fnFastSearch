package store

import (
	"fnsearch/internal/model"
	"fnsearch/internal/query"
)

// Result 查询返回。Items 已按 q.Sort 排好序。
type Result struct {
	Total int64
	Items []model.Entry
}

// Facets 侧栏计数（Listary 风格）：
// Kinds 在「基条件 + 当前时间筛选」上按类型分组；
// Times 在「基条件 + 当前类型筛选」上按时间窗分组。
type Facets struct {
	Kinds map[string]int64 // dir/doc/img/vid/aud/arc/oth
	Times map[string]int64 // today/d7/d30/older（累计窗口）
}

// ReconcileSummary 每日对账的增量结果。
type ReconcileSummary struct {
	Scanned  int // 本次全量扫到的条目数
	Upserted int // 新增或变更的行数（= Added + Changed）
	Added    int // 其中新增行
	Changed  int // 其中字段变更行
	Deleted  int // 索引中存在、磁盘上已不存在的行数
}

// Store 是唯一的索引边界：采集层只产出 Change 流，
// 服务层只消费 Query。日后换 Tantivy / plocate 式 postings，
// 只实现本接口替换 internal/store/sqlite 即可。
type Store interface {
	Open(path string) error
	Close() error

	// Apply 落一批采集事件（原子事务）。OpRemove 若命中目录，
	// 会级联删除其子树（含 fts 同步）。
	Apply(batch []model.Change) error

	// Search 执行解析后的查询。
	Search(q *query.Query) (Result, error)

	// Facets 计算侧栏两组计数：q 为基条件（不含侧栏筛选），
	// kind/mt 为当前选中的侧栏项（可为空）。
	Facets(q *query.Query, kind, mt string) (Facets, error)

	// Count 返回 (文件数, 目录数)。
	Count() (files, dirs int64, err error)

	// Reconcile 用一次全量扫描的结果修正索引：删陈旧行、落变更行。
	Reconcile(fresh []model.Entry) (ReconcileSummary, error)

	Meta(k string) (v string, ok bool, err error)
	SetMeta(k, v string) error
}
