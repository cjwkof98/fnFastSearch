-- fnsearch v1 索引库结构
-- 要求：SQLite >= 3.34（trigram tokenizer）。modernc.org/sqlite 内置版本满足。
-- fts 为自包含表（含正列文本冗余），v1 取维护代码最简；
-- 外部内容表(content=entries)压缩体积列为 v1.1 优化项，结构见 SPEC.md §8。

CREATE TABLE IF NOT EXISTS entries (
  id       INTEGER PRIMARY KEY,
  path     TEXT NOT NULL UNIQUE,
  name     TEXT NOT NULL,
  parent   TEXT NOT NULL,
  is_dir   INTEGER NOT NULL,          -- 0/1
  size     INTEGER NOT NULL DEFAULT 0,
  mtime    INTEGER NOT NULL DEFAULT 0, -- Unix 秒
  kind     TEXT NOT NULL DEFAULT '',   -- v1.1 侧栏类型 dir/doc/img/vid/aud/arc/oth
  pinyin   TEXT NOT NULL DEFAULT '',   -- v1.1 拼音全拼（预留）
  initials TEXT NOT NULL DEFAULT ''    -- v1.1 拼音首字母（预留）
);

CREATE INDEX IF NOT EXISTS idx_entries_mtime  ON entries(is_dir, mtime);
CREATE INDEX IF NOT EXISTS idx_entries_size   ON entries(is_dir, size);
CREATE INDEX IF NOT EXISTS idx_entries_parent ON entries(parent);
CREATE INDEX IF NOT EXISTS idx_entries_kind   ON entries(kind);

CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5(
  name, path,
  tokenize = 'trigram'
);

CREATE TABLE IF NOT EXISTS meta (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
