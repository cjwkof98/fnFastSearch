# fnFastSearch——飞牛文件名秒搜工具 · 规格书 v1

一页版。行为规格取自 FSearch 0.2 系（语法核实自官方 wiki 2026-04 第 14 版，见文末出处）；代码从零实现。产品名为 fnFastSearch；内部应用标识沿用 fnsearch，以保持飞牛应用覆盖升级与网关路径兼容。

**形态**：Go 单二进制 + 内嵌 Web。SQLite（modernc 纯 Go 驱动，`CGO_ENABLED=0` 可直接交叉编译）。目标环境：飞牛 fnOS（Debian 系）。

## 1 数据模型
- `entries`：id、path（唯一）、name、parent、is_dir、size、mtime；另留 pinyin/initails 两列（v0.1 拼音搜索用，先空置）
- `fts`：FTS5 trigram 倒排（name + path 两列），rowid 对齐 entries.id；默认不区分大小写（ASCII）
- `meta`：k-v 运行账目（last_reconcile 等）

## 2 采集（盘 → 事件 → 库，三通道）
- 启动全量：WalkDir 遍历（目录并行池列为 v0.1，SSD 百万级约 10–30s）；排除表（前缀 + glob）拦住网络挂载、快照目录等
- 实时增量：fsnotify 按目录挂 watch；新建目录 → 补挂 watch + 子树补扫；目录删除/改名 → 子树级联删除（含 fts 同步）；500ms 合并落库
- 每日对账：默认 04:30 全量重扫做 diff，修正一切漂移（兜住 inotify 丢事件）

## 3 索引
- WAL + synchronous=NORMAL；trigram 命中子串（≥3 字符）；<3 字符与通配符走 LIKE/GLOB 兜底
- 体积量级：百万文件全库约 0.3–0.8GB（自包含 fts 含冗余文本；外部内容表 content= 压缩列为 v0.1 项）

## 4 查询 v0.0（全部核实自 FSearch wiki）
- 支持：空格 AND；`!` 取反；`*` `?` 通配；`"…"` 整词；`file:`/`folder:` 类型限定；`path:` 全路径；`parent:` 直接子项；`ext:jpg;png`；`size:>20gb`、`size:1mb..5gb`（单位 k/m/g/t，按 1024 计）；`dm:today`、`dm:2024`、`dm:2024-01..2024-06`（粒度到秒）；`regex:".+\.pdf$"`
- v0.1 再放：OR/`()`组合、`case:`/`exact:`、childcount 族、contenttype、depth、empty、last-N 时间段
- trigram 只命中 ≥3 字符；regex 为后置过滤，建议与其它条件联用（全库裸 regex 会扫全量行）

## 5 排序与分页
- `name` / `-name` / `path` / `-size` / `-mtime`；SQL 端 ORDER BY + LIMIT/OFFSET；默认 limit 100、上限 1000；regex 先收敛再分页；加载更多可传 `withTotal=0` 复用首页总数（响应 total=-1），不再重复 count(*)

## 6 服务
- 单端口 `:8099`；`GET /api/search?q&sort&offset&limit`；`GET /api/stats`；`/` 挂 web/ 静态前端（v0.1 交付前端）

## 7 明确不做（v0.0）
- 内容全文检索；多用户权限感知（plocate 语义，管理账号场景暂缓）；MFT/USN 直读（NTFS 专属，Linux 无对应）；拼音索引（列已预留）

## 8 升级路径（引擎可整体替换）
- `Store` 接口（internal/store）是唯一索引边界；日后换 plocate 式 postings / Tantivy 只动 internal/store 一个包
- v0.1 排队项：扫描并行目录池、reconcile 流式 diff（当前全量载入对比）、fts 外部内容表、拼音列填充

## 9 验证与运行
```bash
go mod tidy && go build ./cmd/fnsearch
./fnsearch -roots /vol1 -exclude '/vol1/.snapshot/*,/vol1/docker/*' -addr :8099
curl 'http://nas:8099/api/search?q=file:size:>1gb%20dm:>2026-01-01&sort=-mtime'
```
注意（2026-12-06 更新）：本骨架已在 Windows 本机（Go 1.26）完成验证——go vet 通过；go test 三包全绿（query 语法矩阵、store 存取/级联删除/对账幂等、scanner 遍历与排除规则）；真实服务冒烟通过（全量扫描 <1s、trigram/通配/ext/size/dm/path/parent/regex 九类查询、fsnotify 实时增删改、中文 trigram、排除规则、新建目录整树补挂）。依赖已在 go.sum 锁定（fsnotify v1.9.0、modernc/sqlite v1.64.0，需 Go ≥1.26）；国内网络 GOPROXY 建议 `https://goproxy.cn,direct`。飞牛交叉编译：`$env:CGO_ENABLED='0'; $env:GOOS='linux'; $env:GOARCH='amd64'; go build ./cmd/fnsearch`。

## 10 v0.3 页面设置与内嵌适配（2026-12-07）
- **设置持久化**：`meta` 表 key=`settings` 存 JSON（sched/types/times/custom/exclude）。`GET /api/settings` 读、`POST /api/settings` 写（校验失败 400 + 中文错误）。保存即热生效（调度器重排、排除表重挂过滤、侧栏重渲染），重启不丢；命令行 `-exclude` 等参数退化为**首次启动**初始值。
- **定时对账可配**：sched = enabled + freq(hourly/daily/weekly/monthly) + minute/time/weekday/monthday。语义不变：到点做**全量重扫 diff 对账**（不清库重建），兜住 inotify 丢事件。
- **自定义过滤项**：custom = [{n 名称, q 搜索语法片段}]；侧栏/移动端 chips 点击即把 q 填入搜索框执行。内置「全部」项固定显示不可隐藏；恢复默认 = 内置全显 + custom 清空。
- **排除目录**：用户规则叠加系统默认表。`scanner.Excluded` 按**自身 + 各级祖先**逐级判定（与 WalkDir SkipDir 子树语义一致），故热更新后保留的旧 watch 内事件同样被过滤；保存含排除变更时自动触发一次 `exclude-cleanup` diff 清库。旧 watch 不主动摘除（事件过滤兜底），重启后不再挂。
- **进度与状态**：`GET /api/progress` 返回 state(idle/scanning)、mode、scannedFiles/Dirs、currentPath、speed、files/dirs、dbBytes（**db+wal+shm 三文件合计**，WAL 模式下主文件不代表真实体积）、watches、eventsToday、lastIndexAt、lastReconcile、schedSummary、nextRunAt、history[{at,mode,seconds,scanned,added,removed,changed,ok}]。`POST /api/scan?mode=full|reconcile` → 202 受理 / 409 扫描中 / 400 参数错。状态栏「最近索引」= 索引库最后一次写入（含实时增量），非仅对账时间。
- **内嵌适配**：同源 iframe（`window.parent!==window` 且可访问 `parent.document`）判定为 fnOS 内嵌 → 隐藏应用自身顶栏、设置齿轮下移至搜索按钮旁；跨域或独立打开按独立模式。
- **前端**：设置弹窗四页签（定时对账/界面过滤/排除目录/索引状态）；脏改关闭需确认；索引状态页每秒轮询 progress，扫描进度按 scannedFiles/max(files,scannedFiles) 估算、封顶 99%、完成显 100% 后收起；Esc 优先关弹窗；移动端侧栏转 chips 横滑、弹窗自适应窄屏。
- **验证**：go vet / go test 全绿（含排除祖先语义 3 个回归测试）；冒烟覆盖设置落库与热生效、重启持久化、exclude-cleanup、并发扫描互斥、实时增量与排除过滤；浏览器实测四页签交互、保存联动、自定义 chip 搜索、内嵌模拟与 390px 移动端。

## 11 v0.4 性能监控与入口收敛（2026-12-07）
- **扫描入口合并**：「立即全量扫描」与「立即对账」执行逻辑本来相同（均走 `reconcile.Loop.RunOnce`：WalkDir 全量重扫 → `Store.Reconcile` diff 增/删/改，不清库），唯一差别是历史标签。v0.4 合并为单个「立即对账」按钮；`POST /api/scan` **仅接受 mode=reconcile**，其它值（含 full）→ 400。启动扫描仍为独立通道（直接 upsert、不做 diff、不删陈旧，历史增删改显「—」）。
- **按需采样（硬约束）**：性能数据**只在设置「性能监控」页打开期间采集**，平时零开销。`internal/metrics.Sampler`：`GET /api/metrics?interval=ms` 既是数据读取也是采样心跳（`Ensure` 按需启动 goroutine）；前端离开页签 / 关闭设置 / 点暂停 → 停轮询并 `POST /api/metrics/stop` 立即停采；**租约 = 2×间隔 + 2s**，超期无心跳自动停（防浏览器崩溃漏停）。interval clamp 500..10000ms，默认 2000。
- **指标口径**：进程 CPU = 进程 CPU 时间增量 / 墙钟 / 核数（占整机百分比）；整机 CPU = 1 − idle 增量 / total 增量；进程内存 = RSS（Windows 取 WorkingSet）；整机内存 = 总量 − 可用。CPU 首帧或间隔异常（dt≤0.2s 或 ≥30s）返回 **-1**，前端显「—」且不入趋势。磁盘繁忙 = io 忙碌时间占比（Linux `/proc/diskstats` ioTicksMs），读写字节 = 扇区差 ×512 / dt；按**索引库目录与扫描根所在物理盘**逐块列出（挂载点匹配 → 分区回退整盘，如 nvme0n1p3 → nvme0n1）。`busyPct/readBps/writeBps` 为**指针，nil = 当前平台或首帧不可得**；Windows 开发机无廉价可靠磁盘来源，按盘符列出但三项留空，前端显「—」并给出平台说明。
- **趋势**：服务端保留最近 **60 点**环缓冲（cpuProc/cpuSys/rss/busy 各序列独立追加，-1 不入列），重开页面曲线不丢；前端按各自长度右对齐绘制 SVG 折线，磁盘图带 80% 红色阈值虚线。
- **索引开销**：`progress.SetCommit/CommitMs` 记录落库提交延迟（含 fsync）；`/api/metrics` 的 index 段返回 queueBatches（落库通道积压批次）、commitMs、dbBytes（db+wal+shm）、scanSpeed、scanning。告警口径：磁盘繁忙持续 >80% 或落库延迟 >200ms → 建议把对账挪到低峰或减少扫描根。
- **查询耗时**：`/api/search` 响应新增 **tookMs**（服务端语法解析 + SQL + 排序分页，保留 1 位小数，**不含网络传输与页面渲染**）；状态栏显示「查询 x ms」，>200ms 琥珀、>1s 红色，hover 有口径说明。
- **前端**：设置弹窗第 5 个页签「性能监控」（只读页，无保存按钮）；采样间隔 1/2/5 秒切换、暂停/继续（暂停同步停服务端采样）。修复两处交互：切页签重置 `.mpanes.scrollTop`（避免沿用上一页滚动位置）；窄屏页签横滑时选中项自动滚入可视区。窄屏（≤820px）弹窗页签改横向排列、内容区占满宽度，资源卡两列、趋势图单列，宽表格包 `.tscroll` 横向滚动，消除页面级横向溢出。版本号 → v0.4.0。
- **平台实现**：Linux 读 `/proc/self/stat`（以最后一个 `)` 切分，utime=f[11]、stime=f[12]，tick 100Hz）、`/proc/meminfo`、`/proc/diskstats`、`/proc/mounts`；Windows 走 kernel32/psapi **LazyDLL**（GetProcessTimes / GetProcessMemoryInfo / GetSystemTimes / GlobalMemoryStatusEx），**不引入新依赖**。
- **验证**：`go vet` 0 问题、`go test ./...` 全绿（metrics 包 8 个测试：stat/meminfo/diskstats/mounts 解析、挂载匹配与整盘回退、采样器启停与租约）；冒烟实测 tookMs 返回、mode=full 被 400 拒绝、对账历史正常；浏览器实测性能页数值/趋势/间隔切换/暂停冻结与恢复、离开页签与关闭设置停采；**零采集证明**：服务日志仅在打开性能页时出现「采样启动」、离开/关闭即「采样停止」，关闭后静置 12s 日志零增长；桌面与 390px 移动端截图目检无溢出无重叠。

## 12 飞牛 fnOS 应用包（FPK）打包（2026-12-07）
- **规范依据**：飞牛应用开放平台官方文档 developer.fnnas.com（应用框架 / Manifest / 环境变量 / 应用权限 / 应用资源 / 应用入口 / 图标 / fnpack）。打包工具 `fnpack 1.3.4`（官方下载，Windows 版需自行补 `.exe` 后缀）。
- **工程目录**：`packaging/fnos/` 为应用包源（manifest、config/privilege、config/resource、cmd/ 九个生命周期脚本、app/ui/config 入口、app/ui/images 图标、app/bin/fnsearch 二进制、wizard/、ICON.PNG 64×64、ICON_256.PNG 256×256）。`packaging/build-fpk.ps1` 一键构建，`packaging/tools/fpkfix` 修正权限位，产物落 `dist/`。
- **构建命令**：`powershell -ExecutionPolicy Bypass -File packaging\build-fpk.ps1`（默认双架构）或 `-Arch amd64|arm64`。流程：交叉编译 `CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -ldflags "-s -w"` → `fnpack build --nosign` → fpkfix 修权限 → `dist/fnFastSearch-<version>-<x86|arm>.fpk`。
- **包格式**：`.fpk` = gzip tar，外层含 `manifest`、`config/`、`cmd/`、`wizard/`、`ICON*.PNG` 与 **`app.tgz`**；`app.tgz` 解开即安装后的 `target/` 内容（`bin/fnsearch`、`ui/`、`config/`）。fnpack 会把 manifest 规范化为 `key = value` 对齐格式。
- **Windows 打包坑（已处理）**：① Windows 无执行位，fnpack 产出的 `cmd/*` 与 `bin/fnsearch` 均为 0666 → fpkfix 统一改 0755（其余 0644、目录 0755）；② 脚本必须 LF + UTF-8 无 BOM（manifest 带 BOM 会导致 fnpack 报「Required field source is missing」）；③ `build-fpk.ps1` 自身需 UTF-8 **带 BOM**，否则 PowerShell 5.1 按 ANSI 读取中文致语法错误。
- **运行身份与权限**：`run-as=package`（专用用户 fnfastsearch），不使用 root，不声明 join-groups、data-share、docker-project（`config/resource` 为 `{}`）。文件访问走**用户授权目录**：`disable_authorization_path=false`，应用读取 `TRIM_DATA_ACCESSIBLE_PATHS`（冒号分隔）作为索引根。
- **扫描根推导（v0.4 调整）**：`-roots auto` 时**优先**用授权目录（只取存在的目录），未授权再回退 `DeriveFnOSRoots("/")`（/vol* 下数字开头的用户/团队目录，跳过云盘/网络挂载）。库路径环境变量修正为官方 **`TRIM_PKGVAR`**（兼容旧拼写 `TRM_PKGVAR`）。
- **生命周期**：`cmd/main` 处理 start/stop/status（退出码 0/1/3），nohup 启动 + pid 文件管理，stop 先 SIGTERM 等 10s 再 SIGKILL；`install_init` 建 var/etc 目录，`install_callback`/`upgrade_callback` 补可执行权限，`upgrade_init`/`uninstall_init` 停服，`config_callback` 在授权目录或端口变更后重启服务，`uninstall_callback` **默认保留索引数据**。索引库与日志均在 `TRIM_PKGVAR`，升级不丢、无需重建索引。
- **桌面入口**：`app/ui/config` 注册 `fnFastSearch.main`，`type=iframe`、`port=18099`、`url=/?embed=1`、`allUsers=true`，并配置飞牛 App WebUI 容器（`navigationStyle=custom` 等，需 App ≥1.36.0）。端口型 iframe 与桌面跨域，故前端 `detectEmbedded()` 新增 **`?embed=1` 显式判定**，避免与 fnOS 窗口标题栏出现两层顶栏。
- **签名**：当前为 `--nosign` **本地调试包，不可上架**；正式发布需 `fnpack cert import` 导入开发者私钥证书后去掉 `--nosign`。
- **安装方式**：应用商店左下角「手动安装」上传 .fpk，或 SSH `appcenter-cli install-fpk fnFastSearch-0.7.1-x86.fpk`。安装后到应用设置中**授权要索引的目录**，再启动应用。
- **验证**：fnpack 校验通过并成功出包（x86 4.89 MB / arm 4.51 MB）；解包核对 manifest（platform=x86/arm、中文 UTF-8 正确）、外层与 app.tgz 内层权限（cmd/main 与 bin/fnsearch 均 0755）、脚本零 CR 且 shebang 正确；ELF 头 e_machine 校验 0x3E（x86-64）/0xB7（AArch64）；Git Bash `bash -n` 九个脚本语法全通过；用桩程序实测 `main start→status(0)→stop→status(3)`、`config_callback` 重启后仍在运行、`uninstall_init` 停服，启动参数为 `-db <var>/fnsearch.db -addr 0.0.0.0:18099 -roots auto`。**未做**：真机 fnOS 安装运行（本机无 WSL 发行版、无飞牛设备），磁盘繁忙曲线需装机后验证。

## 13 v0.4.1 真机启动失败修复：btrfs 子卷误判（2026-12-07）
- **故障现象**：fnOS 真机安装后启动即退，日志「[roots] 跳过挂载点（云盘/网络盘）：/vol02/1000-1-xxx」全部用户目录被跳过 →「未找到可索引目录」致命退出。
- **根因**：旧判据用 **st_dev 比较**（子目录 dev ≠ 所在卷 dev 即视为网络挂载）。fnOS 使用 **Btrfs**，用户/团队目录（/vol*/1000*）是 **btrfs 子卷**，内核给子卷分配匿名设备号，st_dev 与父卷不同但物理同盘 → 全部误判。同一缺陷存在于三处：config.DeriveFnOSRoots、scanner.Run 挂载点检测、monitor.watchTree。
- **修复（判据换轨）**：`internal/fsutil` 新增按**文件系统类型**（`syscall.Statfs` 的 f_type magic）判定：拦截 NFS/CIFS/SMB2/smbfs/FUSE（fnOS 云盘）/9p/AFS/Coda/NCP/Ceph；放行 btrfs/ext4/xfs/tmpfs/overlay 等本地类型。`RemoteFS` 按 st_dev 缓存 f_type（同 dev 必同挂载），扫描/监听热路径每目录仅一次 map 查询；statfs 失败时放行（宁可多扫不误杀）。非 Linux 平台 no-op（与旧行为一致）。DevOf/InfoDev 保留（可读性检查/缓存键）。
- **健壮性（未授权不再致命）**：`-roots auto` 推导为空时不再退出，告警后以空 roots 启动（可安装可打开）；启动全量跳过；**`reconcile.RunOnce` 新增 `ErrNoRoots` 守卫**——空 roots 必须拒绝 diff，否则空扫描结果会把 `Store.Reconcile` 的「删陈旧」变成清空全部索引；手动对账回 409 并附授权引导文案。
- **前端引导**：`/api/stats` 与 `/api/progress` 新增 `roots` 字段；roots=0 时搜索页搜索框下方显示琥珀色引导横幅（主页 30s 轮询驱动，状态页签每秒轮询同步），徽章显「待授权目录」，对账按钮禁用并附提示；授权后 config_callback 重启自动开始索引。版本号 → v0.4.1。
- **验证**：新增 4 组回归测试（fsutil magic 分类表含 btrfs 放行/真实本地目录、config 根推导与 auto 空不致命、scanner 空 roots、reconcile ErrNoRoots 不占扫描态）；`go vet` + `go test ./...` 全绿；linux/amd64 与 linux/arm64 交叉 vet+build 通过；Windows 冒烟实测两条路径：空 roots 服务正常启动、stats/progress 返 roots:0、对账 409 文案正确、浏览器横幅显示（桌面+390px 截图目检无溢出，chips 截断为既有横滑设计）；正常 roots 搜索 tookMs 正常、对账后 2008 文件索引完好未被清空、横幅隐藏。**待真机复验**：重装 v0.4.1 后确认 /vol* 用户目录正常入选；如仍异常，索取 `cat /proc/mounts | grep vol` 与 `stat -f /vol02/1000-1-xxx` 输出确认 fstype。

## 14 v0.4.2 桌面白屏修复：入口改用统一网关（2026-12-07）
- **故障现象**：fnOS 桌面打开「文件秒搜」窗口，标题/图标正常但内容区纯白，无任何报错（v0.4.1 装机后）。
- **根因**：旧入口为**端口型 iframe**（protocol=http, port=18099），iframe 直连 `http://NAS-IP:18099`。fnOS 桌面默认 **HTTPS** 访问，浏览器将 HTTPS 页面内的 HTTP iframe 按**混合内容（mixed content）静默拦截**——不显示错误页，呈纯白屏。
- **修复（官方推荐路径）**：入口改用**统一网关**（developer.fnnas.com/docs/core-concepts/gateway-registration）：`app/ui/config` 声明 `gatewayPrefix=/app/fnFastSearch`、`gatewaySocket=app.sock`、`protocol=""`（port 字段移除，网关入口忽略）；iframe 加载**同域** `https://系统域名/app/fnFastSearch/?embed=1`，fnOS 校验会话后经 unix socket 转发，天然无混合内容问题，且获得网关登录态校验。
- **配套改动**：① `cmd/main` 启动追加 `-sock "$TRIM_APPDEST/app.sock"`（TCP 保留供直连调试与 checkport 探活）；② `server.go` 网关前缀常量由 `/app/fnsearch` 对齐为 **`/app/fnFastSearch`**（官方要求 /app/{appname}，大小写敏感）；③ socket 监听失败不再 Fatal（TCP 仍可用），监听成功后 chmod 0777 供网关进程连接；④ `install_callback`/`upgrade_callback` 用官方 `TRIM_UID:TRIM_GID` chown target 目录，保证应用用户可创建 app.sock；⑤ 前端零改动（全部相对路径 fetch，挂前缀下自动带前缀；同域后 detectEmbedded 的 parent 判定亦恢复可用）。
- **验证**：新增 `TestStripGatewayPrefix`（前缀根/子路径/查询串/无前缀/相似前缀/大小写 8 例）；go vet + go test 全绿；本地以 TCP 模拟网关转发路径实测：`/app/fnFastSearch/?embed=1` 页面完整加载、stats/search 相对请求自动带前缀正常返回（2008 文件、tookMs 0.5）、无前缀直连不受影响。**待真机复验**：重装后桌面打开应直接出界面；如仍白屏，浏览器 F12 看 iframe 请求 URL 与控制台报错，并确认服务日志有「unix socket 监听」。
- **安全口径**：网关负责会话校验并转发 X-Trim-Userid/Isadmin/Username 头；本应用为单用户本机索引工具，暂未做按用户隔离（索引根来自应用级授权目录），不信任客户端传入身份；socket 0777 仅限本机进程可达，风险面为本地。

## 15 v0.5 索引目录可视化管理（2026-12-07）
- **需求**：设置中新增「索引目录」页——默认索引目录预填进列表，用户可增删改，保存即热生效。
- **设置模型**：`Settings.Roots []string` 持久化。**nil = 尚未初始化**（旧库无字段，或 v0.7.1 起未授权首启）；**[] 且 `roots_user_set=true` = 用户主动清空**（暂停索引、保留已有数据，不回填）。v0.7.1 对早期未授权首启误存的空列表做空库补救；校验：绝对路径、Clean 后去重、允许空列表；不要求目录存在（暂未挂载/未授权时扫描跳过、UI 标「不可读」）。
- **热生效**：scanner/monitor 的 roots 改 `atomic.Pointer` 快照（`SetRoots`/`Roots`）；保存时 roots 变更 → 双端原子替换 + `RefreshWatches`（移除旧根 watch、补挂新根整树）+ 触发 `roots-change` diff（补扫新增目录、清理移除目录的旧条目）；monitor 事件处理加 `inRoots` 过滤，丢弃残留 watch 的越界事件。索引根以设置为准，`-roots` 仅作首次预填。
- **API**：`GET /api/roots` 返回 `{roots:[{path,readable}], candidates:[...]}`；可读性用 Open+Readdirnames 探测（fnOS 未授权目录可能 stat 成功但 readdir 被拒）；候选 = fnOS 授权目录 ∪ 自动探测目录（去掉已在列表中的）。stats/progress 的 roots 计数改读实时快照。
- **前端**：设置新增「索引目录」页签（六页签：定时扫描/索引目录/过滤条件/排除目录/索引状态/性能监控）：当前列表（可读/不可读标签、逐条移除）、绝对路径输入添加（Enter 快捷）、候选目录一键添加 chips；保存走统一 PUT /api/settings；清空后主页横幅引导添加。
- **测试**：settings 校验/迁移语义（nil vs []）、scanner 热替换、初始预填去重；全量 vet/test 通过。

## 16 v0.6 索引库紧凑化（2026-12-07）
- **动机**：百万行实测全库 772MB（772 B/行），千万级推算 7.7GB；dbstat 拆分显示大头是 FTS 自包含表冗余存的正列文本（fts_data 412MB，占 53%），其次是 parent 列与 parent 索引（合计 132MB）。NAS 场景路径文本约占 3/4，是 trigram 索引的主要膨胀源。
- **方案选型**（10 万行同语料对照，五种结构均验证 `name:"report"` 命中数一致）：A 现状 786 B/行；C 外部内容表 685；G = C + 去 parent 578；I = C + FTS 仅索引 name 435；**H = G + 仅索引 name 328（省 58%，千万级 7.9GB → 3.3GB）**，取 H。`detail=none/col` 已实测排除：trigram 子串查询本质是带引号短语查询，none 报「column queries not supported」、col 报「phrase queries not supported」，**必须 detail=full**。
- **结构变更**：entries 去掉 parent 列与 idx_entries_parent；fts 改 `fts5(name, tokenize='trigram', content='entries', content_rowid='id')`。
- **写路径（手工同步，不用触发器）**：外部内容表上 `DELETE FROM fts WHERE rowid=?` 非法，删除必须用 `INSERT INTO fts(fts,rowid,name) VALUES('delete',?,?)` 并带上**原索引值**。upsertEntry 先 `SELECT id,name`：无旧行则 INSERT entries + 取 LastInsertId + INSERT fts；有旧行则 UPDATE entries，**仅当 name 真变了**才摘旧插新（名字不变时零索引开销）。removeWithin 先取齐 id+name 再删，逐行摘除 FTS。
- **为何弃用触发器**：曾先实现 `entries_fts_ai/ad/au` 三触发器方案，20 万行 A/B 实测发现纯 Go 驱动下触发器开销极大——**触发器 7.2k 行/秒 vs 手工 49k 行/秒（约 6 倍差距）**，且手工方案比 v0.5 老结构（24k 行/秒）还快约 2 倍。故改回手工同步，同步正确性由 `integrity-check` 测试守住。migrateCompact 仍会摘掉库中残留的旧触发器并强制重建索引。
- **查询语义**：① name 子串（≥3 字、正向、无通配）仍走 trigram，性能不变；② `path:` 一律 `entries.path LIKE '%…%'`（原 ≥3 字走 trigram path 列），**子串语义不变，代价是全扫**；③ `parent:` 改「path 前缀范围扫 + 直接子级过滤」——`[prefix, upper)` 命中 path 唯一索引，upper = prefix 末字节 +1（`/`→`0`、`\`→`]`），直接子级判据 `instr(substr(path, length(prefix)+1), sep)=0`；length/substr 全部在 SQL 内按字符计算，避免 Go 字节数与 SQL 字符数在中文路径上错位；不用 LIKE 前缀是因为默认 LIKE 对 ASCII 大小写不敏感、无法走索引。根目录（`parent:/`）取 prefix=sep。
- **契约零变更**：`model.Entry.Parent` 保留，scanEntry 用 `filepath.Dir(path)` 派生；API entryView 本就不含 parent 字段，前端与接口无需改动。
- **迁移 migrateCompact**（必须在 schema.sql 之前）：先摘掉残留触发器与 idx_entries_parent（否则 DROP COLUMN 被拒）→ `ALTER TABLE entries DROP COLUMN parent` → 老 fts（DDL 含 path 或缺 content=）整表 DROP → schema.sql 建新结构 → `INSERT INTO fts(fts) VALUES('rebuild')` 按 entries 现值重灌 → **VACUUM 回收空页**（DROP COLUMN 与旧 FTS 留下的自由页不 VACUUM 文件不会变小）。全新库不触发该路径。
- **实测（100 万行合成 NAS 语料，平均 path 56.6B / name 18.6B）**：
  - **体积**：v0.5 老库 595.0MB（620 B/行，千万级推算 6.20GB）→ 迁移后 **257.6MB（269 B/行，千万级推算 2.69GB），省 56.7%**；迁移耗时 15s，1000000 文件 / 2240 目录零丢失，FTS `integrity-check` 通过。量体积前均强制 `wal_checkpoint(TRUNCATE)`，避免把 WAL 未回收页算进去。
  - **dbstat 拆分（迁移后）**：entries 101.8MB、path 唯一索引 63.6MB、fts_data 42.8MB、size/mtime/kind 索引合计 39.2MB、fts_docsize 9.6MB、fts_idx 0.1MB。
  - **查询（取前 100 条）**：选择性子串 `report_000120` **4ms**（trigram 主路径未退化）；`报告`（2 字走 LIKE）676ms；`path:部门03` 834ms、`path:共享资料` 829ms（原走 trigram path，现全扫，**H 档已知代价**）；`ext:pdf` 947ms；`*报告*` 734ms；`size:>1gb` 397ms；`path:/vol01 regex:^report` 665ms；`file size:>1gb ext:pdf` 1.54s。
  - **parent: 等价性**：四组断言全通过（根 20 / 共享资料 10 / 部门03 10 / 项目07 500），去掉直接子级过滤的「仅前缀」对照分别为 1002240 / 50110 / 5010 / 500，证明过滤生效；EXPLAIN QUERY PLAN 显示 `SEARCH e USING COVERING INDEX sqlite_autoindex_entries_1 (path>? AND path<?)`，确认走索引而非全扫。
  - **写入吞吐（20 万行、同口径 raw 批量、交替两轮）**：v0.5 结构 24k 行/秒（116.0MB）→ v0.6 手工同步 **49k 行/秒（52.1MB）**，快约 2 倍且省 55%；触发器方案仅 7.2k 行/秒。v0.6 **真实生产写路径**（`Open` + `Apply` 批量，含每行一次旧值 SELECT）：20 万行约 **21k 行/秒**；100 万行全量建库 **1m39s（约 10k 行/秒**，规模增大后 B 树/页分裂开销上升），产物 271.0MB（284 B/行），`integrity-check` 通过。
  - **真实 v0.5 库升级冒烟**（2012 文件 / 6 目录）：迁移后数据完好，`f0.dat`、`path:docs`、`path:bulk`、`parent:…\docs`、`parent:…\roots`、`*.dat`、`ext:dat`、`file path:docs` 八组查询命中数全部正确，tookMs ≤ 2.6ms；网页界面渲染、结果列表与侧栏计数正常。
- **升级成本与可观测性**：迁移在 `Open` 内、监听端口之前完成，百万行约 15s，千万行推算数分钟。已加进度日志（`[store] 旧库紧凑化迁移中…` / `[store] 紧凑化迁移完成，耗时 X`，经 `SQLite.Logf` 钩子由 main 注入 `log.Printf`），避免长时间无输出被误判为启动卡死。
- **测试**：`TestCompactMigrationFromV05` 还原真实 v0.5 结构（entries 带 parent + 自包含 fts(name,path)）→ 迁移 → `integrity-check` 校验 FTS 与 entries 完全一致 → 检索语义（name 子串/中文/path:/parent:）→ 迁移后增删仍同步；`TestRenameKeepsFtsInSync` 专攻手工同步最易错的改名/删除分支（同路径改 name，旧词必须不再命中，两次 `integrity-check`）；`TestParentSemantics` 覆盖中文目录、深层只命中直接子级、取反、叠加类型限定（根目录与尾分隔符两例仅在 `/` 平台跑，Windows 下 `\` 结尾会被解析器当转义前缀拒绝）。全量 vet/test 全绿，linux/amd64 与 linux/arm64 交叉编译通过。

## 17 v0.7 查询与写入提速（2026-12-07）
- **原则**：不新增列/索引、不改变默认 API 与搜索语义，保住 v0.6 H 档体积成果。所有 trigram 前置条件都只是「必要子串」，最终仍由原 LIKE/通配条件逐行验证。
- **ext: 前置收敛**：正向扩展名查询把 `.pdf`、`.jpg` 等必要子串组成 FTS OR 组，再做原后缀 LIKE；多扩展名中只有全部达到 trigram 下界才启用，含单字符扩展名时整组回退。目录名带 `.PDF`、大小写混合、`.pdf.tmp` 伪后缀均有回归测试。
- **通配前置收敛**：从 `* ?` 分段中取最长固定片段，≥3 字时先走 name trigram，再执行完整 LIKE；例如 `*report_0001*` 不再全库扫描。短固定片段和负向条件仍走原路径。
- **固定 FTS 连接顺序**：SQLite 普通 JOIN 在叠加 size/mtime 时可能把 entries 选为外层，导致逐行调用 FTS MATCH；本轮 EXPLAIN 实测该错误计划让 20 万行复合查询达到 20–22s。改为 `fts CROSS JOIN entries` 固定 FTS 先收敛、再按 rowid 回表，EXPLAIN 为 `SCAN fts … :M1` + `SEARCH e USING INTEGER PRIMARY KEY`。
- **侧栏聚合**：仅在「已有 trigram 收敛 + 未选侧栏」时，将 Kinds/Times 合并为一次按 kind 分组聚合。曾对所有查询合并，但全库无过滤从约 66–91ms 退化到约 230ms，故全库、短词、path: 等大候选场景保留原两查询路径。
- **分页去重**：`/api/search` 新增可选 `withTotal=0`，仅用于前端「加载更多」；非 regex 查询跳过已知总数的 `count(*)`，响应 `total=-1`，前端沿用首页 total。缺省请求仍返回精确总数；regex 为得到精确总数仍走原全过滤路径。加载更多也不再刷新条件未变的 facets。
- **批量写库**：Apply/Reconcile 在一个事务内按需复用预编译语句（小批次只准备实际用到的语句）；扫描批次 512→2048（进度仍按批刷新，64 批 channel 上限不变）。upsert 改查 id/name/is_dir/size/mtime/kind，完全相同直接返回，避免重启后的启动全量把未变行全部 UPDATE。子树删除改 `DELETE…RETURNING id,name`，语句结束后按原索引值同步 FTS，不再逐行 DELETE entries。
- **20 万行同语料 A/B（取前 100 条，每例 3 轮）**：所有查询 total 与 facets digest 均一致。
  - `*report_0001*`：基线中位数约 **140ms → 2.1ms**；`file size:>1gb ext:pdf`：**1136ms → 164ms（约 6.9 倍）**；`ext:jpg;png`：258ms → 166ms。
  - `ext:pdf` 侧栏：**329ms → 90ms（约 3.7 倍）**；无过滤侧栏约 68ms → 64ms，无退化；path:/短词保持原路径。
  - 新数据写入：v0.6 512 批次约 **6.5–7.0k 行/秒**；预编译后 512 批次约 **8.4k**，2048 批次约 **11.5k 行/秒（总体约 1.6–1.8 倍）**。相同 20 万行重复全量落库 **11.2s → 4.1s（约 2.7 倍）**，后者只做读取比对、不产生逐行 UPDATE。
  - 选择性子串 `report_000120` 仍为约 2ms；数据库 schema 与 FTS 行数不变，`integrity-check` 通过。
- **界面收尾**：桌面结果表头与数据行的四列改按 `minmax(0, …fr)` 分配剩余宽度，避免百分比列合计 100% 后再叠加列间距和内边距造成页面横向溢出；大小与修改时间单元格允许收缩并在必要时省略显示，移动端双行布局不变。
- **验证**：新增大小写/目录扩展名/伪后缀/混合长短扩展名/长通配/SkipTotal/API 参数回归；全量 go vet、go test 与 linux/amd64、linux/arm64 交叉编译通过。**剩余已知瓶颈**：path:、1–2 字短词、纯短片段通配和裸 regex 仍需全扫；若进一步提速需新增索引或独立倒排结构，会重新增加体积，不在本轮无体积代价范围内。

## 18 v0.7.1 未授权首启后的授权回填修复（2026-12-07）
- **故障现象**：首次启动时尚未做 fnOS 数据访问授权，页面提示无索引目录；之后即使完成授权并触发重启，也可能仍保持 `roots=0`，不会自动开始索引。
- **根因**：`InitialFromConfig` 把空目录规范化为非 nil 空切片并保存为 `roots:[]`；重启后设置加载逻辑把它当成用户主动清空，忽略本次启动已读取到的 `TRIM_DATA_ACCESSIBLE_PATHS`。
- **修复**：未授权首启改存 `roots:null`（未初始化）；新增 `roots_user_set` 标记，仅在用户实际修改目录列表时置位。启动检测到授权/推导目录时：nil 正常回填；早期版本遗留的空列表仅在「空索引库 + 非用户主动设置」时补救回填。已有索引或用户主动清空均不覆盖。
- **打包配套**：Windows Git 检出会把 shell 脚本转成 CRLF；`build-fpk.ps1` 在 fnpack 前统一把 `cmd/*` 转为 LF + UTF-8 无 BOM，避免生命周期脚本在 fnOS 上解释异常。
- **验证**：新增首启空目录语义、完整「未授权首启→保存→授权→回填」SQLite 回归及用户清空保护表驱动测试；`go test ./...`、`go vet ./...` 全绿。x86 FPK 实测：4,916,804 字节，SHA-256 `078F5E174D48719521D1BABB1EA7347728C77F9589DD3C6345E28D9173E6DE35`；manifest=0.7.1/x86，ELF `e_machine=62`，二进制与九个 cmd 脚本均 0755、脚本全部 LF，二进制包含新回填标记，页面版本为 v0.7.1。
- **待真机复验**：覆盖安装后确认服务已启动，并完成 fnOS 数据访问授权；授权重启应出现日志「检测到授权目录，索引目录已自动回填」，随后启动全量扫描。

## 19 v0.7.2–0.8.0 文件定位能力验证与交互定稿（2026-12-09 取证，2026-12-10 定稿）
- **目标**：点击文件结果时，在飞牛文件管理器中打开所在目录**并选中该文件**（原实现只能打开目录）。
- **原实现**：前端在宿主 realm 中 `import('/assets/index-*.js')`，调用未公开导出 `m.Ds(目录)`；只接受目录、无选中参数，飞牛升级易失效。
- **官方能力**：`@trimjs/web-app` 0.7.0（自包含 ESM，已内嵌 `internal/api/www/sdk/trim-web-app.js`）提供 `openFileManager(path)`、`openFile(path)`、`showFileDetails(paths, options)`；manifest 需 `micro_app=true`，页面路由类接口无需 api-scope。
- **0.7.2 真机结论（方案不成立）**：`openFileManager` 的语义是「把传入路径**当作目录**打开」，传文件完整路径会被当成文件夹；官方未提供「选中文件」参数。
- **0.7.3 处理**：点击文件改传父目录（消除 0.7.2 回归，文件夹仍传自身）；新增定位能力探测面板，逐个对比官方 `openFileManager`(父目录/完整路径)、桥接 `openFileManagerApp`、`showFileDetails`、`openFile`、内部 `Ds`(完整路径/父目录)，并导出宿主模块疑似相关导出与源码片段，用于确定最终方案。桌面入口 URL 固定为 `?embed=1`，无法附加参数，故验证版在内嵌模式下于右下角常驻「定位探测」入口（`?probe=1` 可直接展开面板）。
- **状态**：验证包，未提交、未发布；探测面板为临时入口，定稿后移除。
- **0.7.3 真机取证结论（fnOS 1.2.1202，同源 iframe，桥接已连通）**：
  - `Ds` 源码证实它只是路由跳转封装：`gQ(Q.FileManager, key, {params:{key, path: 去掉开头 / 的路径}})`，**不含任何选中/高亮参数**；第二参数仅 `{isAdmin}`。传文件完整路径实测**只打开目录、不选中文件**。
  - 官方 `openFileManager(文件完整路径)` 被当作目录（0.7.2 异常）；`openFileManager(目录)` 正常。
  - **`showFileDetails([文件])` 可用**：弹出该文件详情面板；**`openFile(文件)` 可用**：直接打开/预览文件。
  - 宿主 bundle 已压缩，1167 个导出名均为短标识符，按名字过滤无效；如需继续找「选中」能力，只能按源码内容扫描 `gQ`/文件管理器视图的 params 读取（未公开、升级易失效，尚未开展）。
  - **结论**：现有公开与内部接口均不提供「打开目录并选中文件」。可选定稿方向为交互分层（单击定位目录 + 双击/按钮 `openFile` + 详情按钮 `showFileDetails`），或继续逆向取证。
- **0.7.4 取证版（用户选择继续逆向）**：探测面板升级为取证工具，思路是「Ds 只是封装，底层跳转函数可能接受更多 params」：
  - **依赖解析**：用正则从 `Ds.toString()` 动态提取跳转函数、路径解析函数、路由枚举、键枚举四个标识符名（不写死 `gQ/uQ/Q/ZZ`，飞牛改名也能跟上），再尝试从宿主模块导出中取到它们；压缩 bundle 的导出名通常就是内部名，故有较大概率可直接调用。
  - **内容扫描**：宿主 1167 个导出名均为短标识符，按名字过滤无效；改为遍历导出的**函数源码/对象浅层值**，命中 `FileManager|AllFiles|selectFile|selectedPath|reveal|locateFile` 即输出片段（上限 24 条）。
  - **bundle 取证**：同源 `fetch` 主 bundle 文本，按 24 组关键字（selectFile/selectedPath/params.select/query.select/scrollIntoView 等）与 `params|query` 解构正则输出计数+片段；同时提取 chunk 引用名单，自动抓取名字含 file/manager/explorer/folder 的前 3 个 chunk 同样搜索；另提供「指定 chunk」手动抓取入口。输出上限 90000 字符，超出截断并提示分块。
  - **现场试参数**：解析成功后可绕过 Ds 直接调跳转函数，把用户填写的 JSON 合并进 `params`（⑨）或作为 `query`（⑩），路径仍传父目录，用于验证候选选中参数是否生效。
  - **边界**：全部取证在用户本机浏览器内完成，不外发任何数据；输出仅含宿主代码片段，不含凭据。取证面板为临时入口，定稿后整段移除。
- **0.7.5 修复「点⑧没反应」**：真机点击全量取证无任何输出。本地基准测试先排除正则回溯爆炸（8MB 合成压缩文本上 `params/query` 解构正则仅 13ms、线性 indexOf 2ms），故判定为**单步异常被静默吞掉**或**抓 bundle 的 fetch 无超时一直挂起**（按钮置灰后无输出）。改为：
  - **分阶段执行器** `stage(name, fn)`：每步先输出「▶ 开始」，结束输出「✔ 耗时」或「✘ 失败 + stack 前三行」，阶段间 `setTimeout(0)` 让出主线程保证渲染；单步失败不中断后续阶段。
  - **网络超时**：`fetchText(url, ms)` 用 `AbortController` 限时 10s，主 bundle 与每个 chunk 各自计时，失败仅结束 bundle 分支、依赖段仍可用。
  - **秒回模式**：新增「⑧快」按钮（`probeForensics(false)`），只取宿主模块 + 解析 Ds 依赖 + 内容扫描导出，不抓任何网络资源，确保关键证据先拿到。
  - **静默异常可见化**：按钮 handler 外层 try/catch 记录异常；面板启用时注册 `error` 与 `unhandledrejection` 监听，把页面错误与未处理 Promise 异常写进诊断输出（‼ 行）。
  - **扫描健壮性**：`scanExports` 逐个导出 try/catch 并统计已扫描数与读取异常数；单阶段输出上限 20000 字符、总输出上限 90000 字符，超出截断并提示分块。
- **0.7.5 真机取证结论（fnOS 1.2.1202，突破性进展）**：
  - 分阶段修复生效：抓 bundle 16ms、关键字搜索 29ms、chunk 提取 27ms，全部 ✔。
  - **内部名 ≠ 导出名**：按 `Ds` 源码解析出的 `Q`/`ZZ` 在导出中取到的是错的对象（`Q` 是数字枚举）；按内容扫描确认真正的路由枚举导出是 `zs`（值含 `trim.file-manager`），键枚举是 `Js`（值含 `all-files`）。`gQ`/`uQ` 未在导出中取到。
  - **★ 选中能力实锤**：`FileManager.App-*.js` chunk 中存在 `selectedPath` → `J()` 规范化 → `rowSelection:{[path]:true}` 的完整链路，即文件管理器内部本就支持「打开目录 + 选中某行」；`Ft` 回调以 `{selectedPath:e.path}` 调用定位。**尚未确认 `selectedPath` 是否从路由 params 读入**——这是能否从外部传入的最后一环。
  - 另发现跳转函数第三参可为空字符串（`Nn(yi.AllFileManager, z.AllFiles, "")`），签名可能是 `string | {params, query}` 的灵活形式。
- **0.7.6 深度取证版（本轮）**：
  - **枚举按内容识别**：新增 `findEnums(m)`，遍历导出对象的 JSON，按 `"FileManager":"trim.…"` / `"AllFiles":"all-files"` 识别路由/键枚举，不再依赖内部名；`depsText` 同步输出内容识别结果（优先）。
  - **⑬ 深度取证** `deepForensics()`：对 `(ALL)FileManager.App-*` chunk 做 ±700 字符宽上下文搜索（selectedPath / rowSelection / 跳转调用 / params 读取 / 路由参数钩子 / locate·reveal / openFileManager，每模式最多 2 处）；从主 bundle 提取导航类 chunk（navigation / open-app / route-map / openDefaultApps / appview / FileManagerRuntimeProvider / ContentsTabsV2，不写死 hash），在宿主 realm `import` 后列出导出函数源码（≤400 字符、前 30 个），用于找到接受 `(路由, key, {params})` 的跳转函数导出。
  - **⑭ 指定导出试跳转** `probeChunkCall()`：填 chunk 名 + 导出名即可调用；参数留空自动生成模板 `[路由, key, {params:{key, path:父目录去斜杠, selectedPath:文件去斜杠, …额外params}}]` 并回填输入框供修改重试；错误导出名/非法 JSON 均有 ✘ 提示。
  - **验证**：node 语法检查、DOM id 对账（missing none）、⑬⑭ handler 接线；playwright mock 冒烟通过——`findEnums` 在含干扰数字枚举 `Q` 的模块中正确识别 `zs`/`Js`；⑬ 分阶段输出宽上下文与导航导出清单；⑭ 自动模板含去斜杠 `selectedPath` 且真实调用到 mock 跳转函数、错误导出名 ✘ 可见。`go vet` / `go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.7.6-x86.fpk`（4,917,497 字节，SHA-256 `3E3F2FF3354383EE2F43F1DC27994BBB5CBA8F455CA037E5984CC3B536F56B47`）；包内校验：x86-64 ELF、manifest 0.7.6、micro_app=true、os_min 1.2.0、9 个 cmd 脚本 0755+LF 无 BOM、二进制含 0.7.6 取证标记。
  - **状态**：取证包，未提交、未推送、未发布；待真机⑬⑭回传后定稿（若 `selectedPath` 可由 params 驱动则实现选中，否则回落交互分层），定稿后整段移除探测面板。
- **0.7.6 真机取证结论（fnOS 1.2.1202）**：
  - 枚举内容识别生效：`zs`（路由）/`Js`（键）正确取到，⑬全阶段 ✔。
  - **`selectedPath` 不是从路由 params 读的**：FileManager.App-DBXTymFt.js（247,537 字符）内「params 读取」「路由参数钩子」「locate/reveal」「openFileManager」模式全部零命中。选中链路为内部回调 `Ft(e) → wf(e) 取目录 → At(目录, {selectedPath:e.path}) → j({rowSelection, anchorId, rangeFocusId})`；`Ft` 的触发源在 ±700 窗口外，尚未确认。
  - **跳转函数实锤为 `openAppFromCommand(route, key, {params})`**：FileManager.App 内 9 处调用（外部存储/远程连接等 tab 均用它跳转）；它由 hook（`B()`/`qe()`/`ot()`）提供，底层函数（Ds 里的 `gQ`、openDefaultApps 里的 `at`）未直接导出。
  - `navigation-BookUVKm.js` / `route-map-gZ8R5JTN.js` 是登录/oppo 业务路由（redirectTo/routeMap），与应用导航无关，排除；`appview` 是 iframe 应用封装，排除。
  - `FileManagerRuntimeProvider-BFv91U_n.js` 有 101 个导出（0.7.6 只列前 30），含选择状态 store（`K`/`J`/`L`：selectionScope/rowSelection）与 `Kt`（从 `gi().value.path` 取 rootPath）——params store 与 openAppFromCommand 提供者可能在后 71 个导出中。
  - ALLFileManager.App 中 `t(_t.AllFileManager, C.AllFiles, {params:{...e, path}})` 的 `e` 来自 `c().value`（当前 params store），说明 store 值会被整体展开回 params，但是否透传额外字段未确认。
- **0.7.7 链路追踪版（本轮）**：
  - **⑮ `traceForensics()`** 六个阶段：① selectedPath 超宽上下文（±2500×2，覆盖 Ft 定义之后的消费点）；② `Ft` 调用点（`\bFt\b` ±300×8，找触发源是事件订阅/props/命令）；③ chunk import 映射（解析 `import{X as B}from` 语句，输出「源 chunk 导出名→本地名」前 80 条，把 `B`/`gi`/`wf` 等压缩名映射回可导入的导出）；④ 主 bundle `openAppFromCommand` 定义（±700×3）与 `selectedPath` 计数；⑤ RuntimeProvider 第 31–101 个导出（dumpModule 支持偏移）；⑥ 路由 chunk `_...all_-*.js` 的 params 读取/selectedPath/setValue/路由钩子（±500×3）。
  - **⑭ 增强**：chunk 名填 `main` 时改用宿主主模块（getHostModule），可直接调用主 bundle 导出。
  - **验证**：node 语法、DOM id 对账（missing none）、probe acts 全有 handler；playwright mock 冒烟通过——⑮ 六阶段输出齐全（Ft 调用点含事件订阅与 props 两种形态、import 映射 `X→B, Y→gi, Z→wf` 正确、RuntimeProvider 偏移列出 31–40 且不含前 30、路由 chunk params 命中）；⑭ main 调用自动模板并真实送达 mock 跳转函数。`go vet` / `go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.7.7-x86.fpk`（4,918,927 字节，SHA-256 `73C492B53580F5BC89C3DBD89427337DDE73AC1D02364D0DE2C2316111BC8829`）；包内校验：x86-64 ELF、manifest 0.7.7、micro_app=true、9 个 cmd 脚本 0755+LF 无 BOM、二进制含 0.7.7 追踪标记。
  - **状态**：取证包，未提交、未推送、未发布；待真机⑮回传后判定 Ft 触发源与可调用跳转函数，再定稿。
- **0.7.7 真机取证结论（fnOS 1.2.1202，决定性进展）**：
  - **`gQ`（openAppFromCommand 底层）真身**：`gQ=(...e)=>{let t=typeof e[e.length-1]=="object"?e.pop():{}; if(e.length===4){t.params=JSON.parse(e.pop())} mQ.emit(pQ.open, e.map(encodeURIComponent).join("/"), t)}`——跳转只是往 `mQ` 总线发 `open` 事件，params 原样携带；`yQ=()=>({appCommand:mQ, openAppFromCommand:gQ, openAppFromAnchor:hQ, onCommand, offCommand})`。
  - **`openAppFromAnchor`（hQ）接受 URL 字符串**：解析路径段 + `searchParams` 全量转 `params` 后 emit。**import 映射实锤其主 bundle 导出名为 `ws`**（FileManager.App 内 `ws→fi`，用法 `fi("trim.app-center/…?fileTypes=…")`）——可直接外部调用，无需再逆向。
  - FileManager.App 的 import 映射完整拿到：`Ds→Nt`、`zs→yi`、`Js→z`、`Es→Lt`（preview 跳转）、`kl→U`（命令枚举）等；`wf`/`J` 为 chunk 本地函数。
  - 路由 chunk `_...all_-C-pQrzTo.js`（2,833 字符）params/selectedPath/setValue/路由钩子全部零命中——它只是懒加载包装，params→store 同步在别处；**FileManager 侧仍无任何 `params.selectedPath` 读取**。
  - Ft 调用点 ±300×8 混入另一组件的同名 `Ft=Re(w)`（列视图会话），定位 Ft 的消费点未露出，需全量 18 处。
  - RuntimeProvider 31–101 导出已列：含选择状态 reducer（`st`）、列会话（`at`/`ot`）、`Wt`（从 `gi().value.key` 判 tab）等，无直接可用的外部定位入口。
- **0.7.8 实证跳转版（本轮）**：
  - **⑯ `probeAnchor()`（关键实证）**：优先取主模块导出 `ws`（源码含 `searchParams` 校验），找不到则按「searchParams+emit」特征扫描；URL 留空自动生成模板 `trim.file-manager/my-files?key=my-files&path=<父目录去斜杠编码>&selectedPath=<文件去斜杠编码>` 并回填输入框，可改参数名（select/file/name/selected）重试；调用后提示观察「是否打开父目录、目标文件是否选中高亮」。
  - **⑰ `probeNavScan()`**：按特征扫主 bundle 跳转相关导出（`openAppFromCommand|appCommand` / `searchParams+emit` / `encodeURIComponent+emit+JSON.parse`，命中≤20、源码≤500 字符）；输出命令枚举 `U`（导出名 kl，0.7.7 映射实锤）；Ft 全量调用点（`\bFt\b` 18×±200）。
  - **验证**：node 语法、DOM id 对账（missing none）、probe acts 全有 handler；playwright mock 冒烟通过——⑯ 模板 URL 编码正确、mock ws 收到 params{key,path,selectedPath}、观察提示输出；⑰ 命中 ws/gQ 特征/yQ 特征三类导出、命令枚举含 LocateFile、Ft 全量阶段输出正常。`go vet` / `go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.7.8-x86.fpk`（4,919,973 字节，SHA-256 `FFB629E8BD57A6B416E213F47B15965D7E337A94ABDF797DACC1055EF7527A80`）；包内校验：x86-64 ELF、manifest 0.7.8、micro_app=true、9 个 cmd 脚本 0755+LF 无 BOM、二进制含 0.7.8 实证标记。
  - **状态**：取证包，未提交、未推送、未发布。⑯ 是最终判定实验：若选中→用 ws(anchor URL) 定稿；若不选中→结合⑰的 Ft 消费点与命令枚举判定是否存在外部定位入口，否则回落交互分层（单击定位目录 + 双击 openFile + 详情 showFileDetails）。
- **0.7.8 真机实证结论（fnOS 1.2.1202，逆向收尾）**：
  - ⑯ 直接调 `ws`（openAppFromAnchor）带 `selectedPath` 跳转：**只打开父目录，目标文件未选中**——anchor URL 的 query 虽全量转 params，但 FileManager 侧无任何消费点，实证不选中。
  - ⑰ 实锤 `Ft` 身份：`Vf({action:e,…,open:Mt,openContainingFolder:Ft,showFileDetails:lt,…})`——**Ft 就是内部右键/动作菜单「打开所在文件夹」的处理器**，只对应用内已选中文件项触发，无法从外部携带任意路径调用；含 selectedPath 的组件属 AppShareFiles tab 视图。
  - 命令枚举 `U`（导出名 kl）全量 40 项逐一核对：**无 Locate/Reveal/OpenContainingFolder 类命令**，外部可发命令恰好就是官方 SDK 已封装的那些。
  - **结论性判定：飞牛当前版本不存在「打开目录并选中高亮文件」的外部入口**，继续逆向无收益；按用户确认回落交互分层定稿。
- **0.8.0 交互定稿（2026-12-10，用户确认「单击定位 + 双击打开」方案）**：
  - **交互**：文件结果单击→延迟 250ms 打开所在目录（给双击让路）；双击→取消单击定时器、官方 `openFile` 直接打开/预览；行内新增「打开/详情」按钮（`openFile` / `showFileDetails([path])`，移动端无双击的等效入口）；文件夹单击打开自身。打开文件失败回退打开所在目录；目录打开失败回退旧 Ds 接口（与 0.7.3 一致）。
  - **实现**：结果行改 5 列网格（名称/路径/大小/修改时间/操作），表头同步；移动端操作列并入首行右侧；行 `user-select:none` 避免双击选中文本；状态栏提示「单击定位 / 双击打开」。
  - **清理**：探测面板 HTML/CSS、全部取证函数（①–⑰、枚举识别、chunk 导入、import 映射、bundle 抓取等约 28.5KB 代码）与 `?probe=1` 入口整段移除；仅保留 `hostMainSrc`（getHostModule 依赖）与官方 SDK/Ds 回退链路。
  - **验证**：node 语法、DOM id 对账（98 个静态引用 missing none）、取证残留零命中；playwright mock 冒烟 8 项全过、0 控制台错误（单击 120ms 未触发/250ms 后开父目录、双击仅 openFile 无目录跳转、双击不选中文本、打开/详情按钮直达、文件夹单击即开、SDK 失败回退提示、移动端按钮可见可用）；`go vet` / `go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.8.0-x86.fpk`（4,908,861 字节，SHA-256 `5D72531EC34D5DD91695E464BE6713CF20CA5DEA805354F19CE61627E66E519C`）；包内校验：x86-64 ELF、manifest 0.8.0、micro_app=true、os_min 1.2.0、9 个 cmd 脚本 0755+LF 无 BOM、内嵌 www 含 0.8.0 交互标记且取证标记零残留、ui url 不变。
  - **状态**：已发布（2026-12-10，用户确认）。提交 `57568f0`（rebase 到远端许可证变更 `4e89912` Apache-2.0→GPL-3.0 之上；4 个图标为用户未提交改动，stash 保护后已恢复）推送 main；Release v0.8.0（id 476706370）指向同一提交，附件 state=uploaded、平台 digest 与本地 SHA-256 一致；发布前隐私扫描零命中。新交互真机装机复验待做。
- **0.8.1 行内按钮悬停显示（2026-12-10，用户反馈「每行常显碍眼」）**：
  - **改动**：`.opbtn` 默认 `opacity:0;visibility:hidden`（保留占位，行宽不跳动），`.row:hover`/`.row:focus-within` 时显示；`@media (hover:none)` 触屏设备与 ≤720px 窄屏常显，保住移动端等效入口。纯 CSS，交互逻辑不变。
  - **验证**：node 语法通过；playwright 冒烟 6 项全过、0 控制台错误（默认隐藏、悬停显示且 opcell/namecell 宽度不变、移开复隐、悬停点击 openFile 回归、键盘聚焦可见、移动端常显）；`go vet`/`go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.8.1-x86.fpk`（4,908,933 字节，SHA-256 `10C84B57AF4FE3213291DBAA990747ED486ADBA5CD1742A855F2EC7AB3AE97E8`）；包内校验：x86-64 ELF、manifest 0.8.1、micro_app=true、9 脚本 0755+LF 无 BOM、内嵌 www 含悬停标记、ui url 不变。
  - **状态**：已发布（2026-12-10，用户确认）。提交 `f06145a` 推送 main；Release v0.8.1（id 476716172）指向同一提交，附件 state=uploaded、平台 digest 与本地 SHA-256 一致；发布前隐私扫描零命中。真机装机复验待做。
- **0.8.2 版本号状态栏常显（2026-12-10，用户反馈「界面看不到版本号」）**：
  - **原因**：版本号原只在顶栏（`#ver`），飞牛桌面内嵌模式为免双层标题栏隐藏整个顶栏（`.app.embedded .top{display:none}`），故看不到。
  - **改动**：底部状态栏右侧新增 `#ver2`（`.verline`，11.5px 弱化色），初始化时从 `#ver` 同步文本，单一版本源；独立模式顶栏版本号保留。移动端 kbdline 隐藏但 verline 不受影响。
  - **移动端顶栏保留（2026-12-12，用户反馈「飞牛App WebView 无客户端标题栏，与桌面情况不同」）**：`.app.embedded .top` 隐藏、`.app.embedded .setbtn2` 显示与 `.app.embedded .searchzone` 顶距调整全部移入 `@media (hover:hover)`——仅桌面（鼠标设备）隐藏顶栏避免双层并显示行内设置按钮；移动端（触屏设备）内嵌保留自身顶栏（标题/版本/设置），无双设置按钮。playwright 三场景验证：桌面内嵌顶栏隐藏且 setbtn2 显示、触屏内嵌（390×844 hasTouch）顶栏显示 42px 且 setbtn2 隐藏、独立模式顶栏显示。此改动未提交：GitHub v0.8.2 已发布为旧行为，本改动随商店首发入库对齐。
  - **验证**：node 语法、DOM id 对账（missing none）；playwright 冒烟 3 项全过、0 控制台错误（内嵌模式顶栏隐藏而 ver2 可见、独立模式两处一致、移动端可见）；`go vet`/`go test -count=1` 全绿。
  - **产物**：`dist/fnFastSearch-0.8.2-x86.fpk`（4,909,193 字节，SHA-256 `CAABB81DA41A0B054FFB02D6AD97419B4F45D7FCD1A2EA9BBB505451CF9367F7`）；包内校验：x86-64 ELF、manifest 0.8.2、micro_app=true、9 脚本 0755+LF 无 BOM、内嵌 www 含 ver2 标记、ui url 不变。
  - **状态**：已发布（2026-12-10，用户确认）。提交 `aa4a8fd` 推送 main；Release v0.8.2（id 476748480）指向同一提交，附件 state=uploaded、平台 digest 与本地 SHA-256 一致；发布前隐私扫描零命中。真机装机复验待做。
- **0.8.3 移动端内嵌保留顶栏 + 商店首发准备（2026-12-12）**：
  - **改动**：manifest version=0.8.3；changelog 定稿为单条用户文案（0.8.2+0.8.1+移动端顶栏合并，166 字）；顶栏显示规则按 0.8.2 补充条目（`@media (hover:hover)` 桌面隐藏、触屏保留）；main.go 版本注释同步。
  - **背景**：开发者证书已配置（私钥存本机独立目录、不进仓库不进包；fnOS App Center CA 签发，有效期 2026-12-12 至 2027-12-12，已 fnpack cert import）；Windows 签名构建不跑 fpkfix（实证其重打 app.tgz/改写 manifest 会破坏内容哈希）；开发者中心已接受签名包上传（签名与包名归属校验通过，应用条目包名=fnFastSearch）。
  - **验证**：playwright 三场景（桌面内嵌顶栏隐藏且 setbtn2 显示、触屏内嵌 390×844 顶栏显示 42px 且 setbtn2 隐藏、独立模式顶栏显示）；`go vet`/`go test -count=1` 全绿；包内 manifest 0.8.3、二进制含 v0.8.3 与 hover:hover 规则、16/16 内容哈希与证书指纹一致。
  - **产物**：`dist/fnFastSearch-0.8.3-x86-signed.fpk`（4,909,445 字节，SHA-256 `706C9C52EC576B55C0C16B5B28FF200CE5485F97CBC815BBF016F50199FEF0B7`）；版本号递增，可直接覆盖升级 0.8.2。
  - **状态**：本地交付。商店上传（删 0.8.2 预览版本后传 0.8.3）、NAS 真机安装复验（安全校验 + 应用运行 + 移动端顶栏）、审核提交与发布待用户操作；manifest/index.html/main.go/SPEC 改动未提交，GitHub 发版与提交待用户确认。
- **0.8.5 移动端内嵌状态栏/悬浮胶囊避让（2026-12-12，用户真机截图对照飞牛官方应用诊断）**：
  - **原因（真机实测，1008×2208 截图）**：飞牛App 以沉浸式 WebView 打开第三方应用，内容从 y=0 起步——标题行占屏 0→5.6% 与系统状态栏 0→5.6% 完全重叠（顶栏从未处理顶部安全区，底部有 env(safe-area-inset-bottom) 顶部漏）；客户端不为第三方应用画标题栏、只给右上悬浮胶囊（更多/关闭），实测占屏 7.0→11.2%、右缘 95.5%（约 87×35 CSS px、右距约 17px），压在搜索输入行与蓝色搜索按钮上半部。官方应用由客户端画完整标题栏（返回+居中标题+胶囊）故无此问题。
  - **改动**：`@media (hover:none)` 内新增三条——`.app.embedded{padding-top:max(env(safe-area-inset-top,0px),48px)}`（env 失效 48px 兜底，实测状态栏 47px）、`.app.embedded .top{padding-right:112px}`（胶囊避让，胶囊浮于顶栏右端空白区，等价官方「标题+胶囊」布局）、`.app.embedded .status .verline{display:none}`（顶栏可见后状态栏版本号去重）。桌面内嵌、手机浏览器直开不受影响；版本 0.8.3→0.8.5（跳过 0.8.4，用户指定）。
  - **验证**：playwright 三场景（触屏内嵌 appPaddingTop 48px、topRectTop 48、paddingRight 112px、verline 隐藏、setbtn2 隐藏；桌面内嵌与独立模式各计算值与 0.8.3 完全一致）；`go vet`/`go test` 全绿；包内二进制含三条新规则、16/16 内容哈希与证书指纹一致。
  - **产物**：`dist/fnFastSearch-0.8.5-x86-signed.fpk`（4,909,952 字节，SHA-256 `A8538FA82169EBD2E71B4B1550A5AF09137B395CACC46640807CC8F4B336E681`）；changelog 追加移动端避让说明（共 254 字）。
   - **状态**：本地交付。真机复验（飞牛App 内顶栏避开状态栏、胶囊浮于顶栏留白区、无遮挡）、商店删 0.8.3 预览传 0.8.5、提交推送与 GitHub 发版待用户操作。
- **0.8.6 移动端 WebUI 容器修正（2026-12-12，用户要求参考玄览等开源飞牛应用设置）**：
   - **复核**：最新真机截图 1216×2640 的本地像素分析显示，顶部状态栏区域 y=0–160 几乎全白且暗色像素为 0，强烈指向状态栏白底白字不可读；y=160–320 已出现标题文字暗色像素，说明 0.8.5 的内容下移部分生效，但未解决容器异常。官方《应用入口》明确：`feature.app` 仅飞牛App 1.36.0+ 生效；`navigationStyle=custom` 隐藏默认导航栏内容和后退按钮，仅保留右上角菜单；`navigationBarTextStyle=white` 使用白色状态栏前景。玄览（magicindex/ArcaneVision）的 `pkg/ui/config` 只有入口信息、无 `feature.app`，使用默认原生导航栏。
   - **原因**：项目初始 `app/ui/config` 即包含 `navigationStyle=custom` 与 `navigationBarTextStyle=white`，并非 0.8.5 新增；前者使应用依赖自绘顶栏，后者与白色背景叠加造成状态栏不可读。0.8.5 的 CSS 避让只能缓解重叠，不能修正宿主容器设置。
   - **改动**：删除 `feature.app` 整块，保留 `/app/fnFastSearch/?embed=1` 与 `allUsers=true`，回到飞牛App 默认原生导航栏；内嵌模式不再区分桌面与触屏，统一 `.app.embedded .top{display:none}`、`.app.embedded .searchzone{padding-top:10px}`、`.app.embedded .setbtn2{display:flex}`；删除 0.8.5 的 48px 顶部兜底、112px 右避让和状态栏版本号隐藏规则。独立浏览器仍保留自绘顶栏；内嵌底部版本号常显；manifest、页面版本号与 main.go 注释同步至 0.8.6，0.8.3/0.8.5 的移动端内嵌自绘顶栏策略废止。
   - **验证**：`go vet ./...`、`go test -count=1 ./...` 全绿；playwright 三场景通过——触屏内嵌 `embedded=true`、额外顶距 0、自绘顶栏隐藏、行内设置按钮与底部 v0.8.6 显示，桌面内嵌结果一致，触屏独立模式保留自绘顶栏且隐藏行内设置按钮；包内 `ui/config` 不含 `feature.app`、入口 URL 不变，二进制含 v0.8.6 与新规则且旧 48px 规则移除，16/16 内容哈希与证书 DER 指纹一致。
   - **产物**：`dist/fnFastSearch-0.8.6-x86-signed.fpk`（4,910,015 字节，SHA-256 `C2E35302DC65EBDC9D9ED7FF158D4E9A062DD5755F56535520DC533F6B904105`）。
   - **状态**：本地构建与模拟验证完成，真机问题尚不能视为已解决。覆盖安装后复验原生标题/返回、状态栏可读性、无双标题栏或遮挡、行内设置按钮和底部 v0.8.6；商店预览包替换、Git 提交推送与 Release 均待用户明确指示。

- **0.8.7 移动端排版与系统深色模式（2026-12-12）**：
   - **改动**：主界面新增浅色/深色表面变量，使用 `prefers-color-scheme` 跟随系统，保留文件秒搜蓝色识别且不增加常驻主题按钮；覆盖搜索区、筛选菜单、结果、状态、告警及设置弹窗。移动端搜索/搜索按钮/行内设置按钮统一 46px，筛选 chips 32px，结果改为名称+大小、完整路径、修改时间+操作的卡片式三层布局，操作按钮 30px，底部状态栏收敛并隐藏最近索引；设置弹窗适配窄屏、横向页签与表单单列。操作按钮绝对定位时使用 `grid-area:auto`，避免 Grid 区域导致位置偏高。
   - **验证**：前端 JS 语法、`go vet ./...`、`go test -count=1 ./...` 全绿；Playwright 六场景通过——320/390 手机浅色与深色、内嵌与独立、1280 桌面浅色与深色，均无横向溢出、无按钮越界或文字重叠、无脚本错误；搜索、清空、筛选、排序、设置页签和桌面悬停按钮通过；名称/次要文字/主按钮关键对比度最低 4.55:1。
   - **构建与包校验**：Windows fnpack 1.3.4 候选包的生命周期脚本及二进制为 0666，已隔离且未交付；最终包改用用户授权的 NAS 独立临时目录与官方 Linux fnpack 1.3.4 签名构建，显式指定签名材料，不修改 NAS 全局证书配置。包内 16/16 内容哈希一致，9 个外层生命周期脚本与主程序均 0755、脚本 LF 且无 BOM；主程序与本机构建逐字节一致，manifest=0.8.7，内嵌 v0.8.7、深色主题及移动按钮修正均存在，`ui/config` 无 `feature.app`、原生导航入口不变，开发者证书 DER 指纹匹配。随后按用户要求调整 changelog（去除比较表述、改用 <br> 分行），在本地按同一签名输入格式重签，app.tgz 与二进制保持不变。
   - **产物**：`dist/fnFastSearch-0.8.7-x86-signed.fpk`（4,910,974 字节，SHA-256 `4F9B51C2E2D6C7362C707DC9CC9D9F202ECADA45106401C4A472E73DEC861BB3`）。
   - **状态**：本地构建与模拟验证完成。真机覆盖安装后复验系统明暗切换、移动端结果卡片与操作按钮、设置弹窗、飞牛App 原生标题/返回与状态栏可读性；商店预览包替换、Git 提交推送与 Release 均待用户明确指示。

- **0.8.8 接口鉴权与直连入口关闭（2026-12-13）**：
   - **审核问题**：应用直连 18099 端口未做访问鉴权，局域网未登录请求可检索用户文件名及完整路径、读取索引配置，并通过 `POST /api/settings` 修改设置。
   - **改动**：`cmd/main` 不再监听 TCP（`-addr ""`），仅保留统一网关 unix socket；manifest 移除 `service_port` 并置 `checkport=false`。`internal/api` 新增 `requireGatewayUser` 中间件：所有请求必须携带网关转发的 `X-Trim-Userid`，否则 401；`POST /api/settings`、`POST /api/scan`、`POST /api/metrics/stop` 要求 `X-Trim-Isadmin=true`，否则 403。前端版本号与主程序注释同步至 0.8.8。
   - **验证**：`go fmt`、`go vet ./...`、`go test -count=1 ./...` 全绿；新增鉴权单测覆盖缺用户头 401、非管理员改设置 403、管理员放行；包校验 16/16 内容哈希一致、签名验证通过、外层 23 项/内层 10 项权限正确（脚本与主程序 0755），二进制含 `v0.8.8`、`X-Trim-Userid`、`X-Trim-Isadmin` 标记，`cmd/main` 不含 `0.0.0.0`/`18099` 且为 LF 无 CR。
   - **产物**：`dist/fnFastSearch-0.8.8-x86-signed.fpk`（4,874,948 字节，SHA-256 `375C6B733A21FF09001D63C843C19EEFE13BCFF7360C201FB18B639363C68E27`）。
   - **状态**：本地构建与模拟验证完成，待重新提交商店审核。

## 出处
- FSearch 仓库（cboxdoerfer/fsearch）与 wiki《Search-syntax》2026-04 第 14 版：语法与行为规格依据
- plocate（trigram 倒排先例）、Everything（交互标杆）
- 飞牛开发者文档《应用入口》：https://developer.fnnas.com/docs/core-concepts/app-entry/index.md
- 玄览 / Arcane Vision（magicindex/ArcaneVision）：https://github.com/magicindex/ArcaneVision ，对比 `pkg/ui/config` 与 `pkg/manifest.in`

> AI生成
