-- fnsearch 索引库结构（v0.6 紧凑化：外部内容 FTS + 去 parent 冗余）
-- 要求：SQLite >= 3.35（trigram tokenizer、ALTER TABLE DROP COLUMN）。modernc.org/sqlite 内置版本满足。
-- 体积优化（百万行实测 595MB → 258MB，省 56.7%；千万级推算 6.2GB → 2.7GB）：
--   ① fts 改外部内容表(content=entries)，不再冗余存 name 文本；
--   ② fts 仅索引 name（path 占文本 3/4，是 trigram 大头）；path: 查询改 entries.path LIKE；
--   ③ 去掉 parent 列与 parent 索引（parent 可由 path 派生）；parent: 查询改 path 前缀范围扫 + 直接子级过滤。
-- FTS 同步由 store 写路径手工维护，不用触发器：20 万行 A/B 实测触发器方案 7.2k 行/秒、
-- 手工方案 49k 行/秒（纯 Go 驱动下触发器开销约 6 倍），且手工方案比 v0.5 老结构（24k 行/秒）还快一倍。
-- 外部内容表的写入约定：新增 INSERT INTO fts(rowid,name)；删除必须用
-- INSERT INTO fts(fts,rowid,name) VALUES('delete',?,?) 并带上原索引值（普通 DELETE 非法）。

CREATE TABLE IF NOT EXISTS entries (
  id       INTEGER PRIMARY KEY,
  path     TEXT NOT NULL UNIQUE,
  name     TEXT NOT NULL,
  is_dir   INTEGER NOT NULL,          -- 0/1
  size     INTEGER NOT NULL DEFAULT 0,
  mtime    INTEGER NOT NULL DEFAULT 0, -- Unix 秒
  kind     TEXT NOT NULL DEFAULT '',   -- 侧栏类型 dir/doc/img/vid/aud/arc/oth
  pinyin   TEXT NOT NULL DEFAULT '',   -- 拼音全拼（预留）
  initials TEXT NOT NULL DEFAULT ''    -- 拼音首字母（预留）
);

CREATE INDEX IF NOT EXISTS idx_entries_mtime ON entries(is_dir, mtime);
CREATE INDEX IF NOT EXISTS idx_entries_size  ON entries(is_dir, size);
CREATE INDEX IF NOT EXISTS idx_entries_kind  ON entries(kind);

-- detail 必须为 full（默认）：trigram 子串查询本质是带引号短语查询，
-- detail=none 报「column queries not supported」、detail=col 报「phrase queries not supported」。
CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5(
  name,
  tokenize = 'trigram',
  content = 'entries',
  content_rowid = 'id'
);

CREATE TABLE IF NOT EXISTS meta (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);