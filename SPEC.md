# fnFastSearch——飞牛文件名秒搜工具 · 规格书 v1

一页版。行为规格取自 FSearch 0.2 系（语法核实自官方 wiki 2026-04 第 14 版，见文末出处）；代码从零实现。产品名为 fnFastSearch；内部应用标识沿用 fnsearch，以保持飞牛应用覆盖升级与网关路径兼容。

**形态**：Go 单二进制 + 内嵌 Web。SQLite（modernc 纯 Go 驱动，`CGO_ENABLED=0` 可直接交叉编译）。目标环境：飞牛 fnOS（Debian 系）。

## 1 数据模型
- `entries`：id、path（唯一）、name、parent、is_dir、size、mtime；另留 pinyin/initails 两列（v1.1 拼音搜索用，先空置）
- `fts`：FTS5 trigram 倒排（name + path 两列），rowid 对齐 entries.id；默认不区分大小写（ASCII）
- `meta`：k-v 运行账目（last_reconcile 等）

## 2 采集（盘 → 事件 → 库，三通道）
- 启动全量：WalkDir 遍历（目录并行池列为 v1.1，SSD 百万级约 10–30s）；排除表（前缀 + glob）拦住网络挂载、快照目录等
- 实时增量：fsnotify 按目录挂 watch；新建目录 → 补挂 watch + 子树补扫；目录删除/改名 → 子树级联删除（含 fts 同步）；500ms 合并落库
- 每日对账：默认 04:30 全量重扫做 diff，修正一切漂移（兜住 inotify 丢事件）

## 3 索引
- WAL + synchronous=NORMAL；trigram 命中子串（≥3 字符）；<3 字符与通配符走 LIKE/GLOB 兜底
- 体积量级：百万文件全库约 0.3–0.8GB（自包含 fts 含冗余文本；外部内容表 content= 压缩列为 v1.1 项）

## 4 查询 v1（全部核实自 FSearch wiki）
- 支持：空格 AND；`!` 取反；`*` `?` 通配；`"…"` 整词；`file:`/`folder:` 类型限定；`path:` 全路径；`parent:` 直接子项；`ext:jpg;png`；`size:>20gb`、`size:1mb..5gb`（单位 k/m/g/t，按 1024 计）；`dm:today`、`dm:2024`、`dm:2024-01..2024-06`（粒度到秒）；`regex:".+\.pdf$"`
- v1.1 再放：OR/`()`组合、`case:`/`exact:`、childcount 族、contenttype、depth、empty、last-N 时间段
- trigram 只命中 ≥3 字符；regex 为后置过滤，建议与其它条件联用（全库裸 regex 会扫全量行）

## 5 排序与分页
- `name` / `-name` / `path` / `-size` / `-mtime`；SQL 端 ORDER BY + LIMIT/OFFSET；默认 limit 100、上限 1000；regex 先收敛再分页

## 6 服务
- 单端口 `:8099`；`GET /api/search?q&sort&offset&limit`；`GET /api/stats`；`/` 挂 web/ 静态前端（v1.1 交付前端）

## 7 明确不做（v1）
- 内容全文检索；多用户权限感知（plocate 语义，管理账号场景暂缓）；MFT/USN 直读（NTFS 专属，Linux 无对应）；拼音索引（列已预留）

## 8 升级路径（引擎可整体替换）
- `Store` 接口（internal/store）是唯一索引边界；日后换 plocate 式 postings / Tantivy 只动 internal/store 一个包
- v1.1 排队项：扫描并行目录池、reconcile 流式 diff（当前全量载入对比）、fts 外部内容表、拼音列填充

## 9 验证与运行
```bash
go mod tidy && go build ./cmd/fnsearch
./fnsearch -roots /vol1 -exclude '/vol1/.snapshot/*,/vol1/docker/*' -addr :8099
curl 'http://nas:8099/api/search?q=file:size:>1gb%20dm:>2026-01-01&sort=-mtime'
```
注意（2026-12-06 更新）：本骨架已在 Windows 本机（Go 1.26）完成验证——go vet 通过；go test 三包全绿（query 语法矩阵、store 存取/级联删除/对账幂等、scanner 遍历与排除规则）；真实服务冒烟通过（全量扫描 <1s、trigram/通配/ext/size/dm/path/parent/regex 九类查询、fsnotify 实时增删改、中文 trigram、排除规则、新建目录整树补挂）。依赖已在 go.sum 锁定（fsnotify v1.9.0、modernc/sqlite v1.64.0，需 Go ≥1.26）；国内网络 GOPROXY 建议 `https://goproxy.cn,direct`。飞牛交叉编译：`$env:CGO_ENABLED='0'; $env:GOOS='linux'; $env:GOARCH='amd64'; go build ./cmd/fnsearch`。

## 出处
- FSearch 仓库（cboxdoerfer/fsearch）与 wiki《Search-syntax》2026-04 第 14 版：语法与行为规格依据
- plocate（trigram 倒排先例）、Everything（交互标杆）

> AI生成
