// fnsearch：飞牛 fnOS 文件名秒搜工具（行为规格源自 FSearch，代码从零实现）。
// 数据流向：扫描/监听/对账 → chan Change → apply worker → SQLite；
// 查询：TCP / unix socket → /api/search → query.Parse → Store.Search。
// v0.3：运行时设置（SQLite meta）+ 四档调度 + 排除热更新 + 进度接口。
// v0.4：性能监控按需采样（/api/metrics）+ 查询耗时 tookMs + 扫描入口合并。
// v0.4.1：挂载点判定改按文件系统类型（修复 btrfs 子卷误判）；空 roots 不致命退出。
// v0.4.2：启用 fnOS 统一网关（unix socket），修复 HTTPS 桌面下端口型 iframe 混合内容白屏。
// v0.5：索引目录进设置（默认预填、可增删、保存热生效）。
// v0.6：外部内容 FTS + 去 parent 冗余，索引库紧凑化。
// v0.7：trigram 前置收敛、固定连接顺序、批量预编译与分页去重复计数。
// v0.7.1：修复未授权首启固化空目录，授权后可自动回填。
// v0.7.3：官方 openFileManager 语义为「按目录打开」，文件点击改传父目录；附 ?probe=1 定位能力探测面板（验证用）。
// v0.7.4：取证版——解析 Ds 依赖（跳转/路径解析/路由枚举）、按源码内容扫描宿主导出、抓 bundle 搜选中参数，并支持自定义 params/query 跳转。
// v0.7.5：取证分阶段化——即时输出与单步容错、fetch 超时、仅依赖秒回模式、静默异常捕获（修复点⑧无反应）。
// v0.7.6：深度取证——枚举按内容识别、FileManager chunk 宽上下文搜索、导航 chunk 导出清单、指定导出带 selectedPath 试跳转。
// v0.7.7：链路追踪——Ft 调用点、import 映射、openAppFromCommand 定义、路由 chunk params、RuntimeProvider 剩余导出；⑭支持 main。
// v0.7.8：实证跳转——⑯调 openAppFromAnchor(ws) 带 selectedPath 试选中；⑰扫跳转导出/命令枚举/Ft 全量调用点。
// v0.8.0：交互定稿——文件单击定位（打开所在目录）、双击打开文件、行内打开/详情按钮；取证结论：飞牛无外部选中入口，全走官方接口；探测面板与取证代码整段移除。
// v0.8.1：行内打开/详情按钮改为悬停该行时显示（占位不变）；触屏/窄屏常显，键盘聚焦可见。
// v0.8.2：版本号在底部状态栏右侧常显（内嵌模式顶栏隐藏导致看不到版本号）。
// v0.8.3：移动端（触屏设备）内嵌保留自身顶栏，桌面内嵌仍隐藏避免双层；开发者证书签名，商店首发。
// v0.8.5：移动端内嵌状态栏/悬浮胶囊避让（内容下移 48px 兜底 + 顶栏右侧 112px 留白），状态栏版本号去重。
// v0.8.6：飞牛App 容器对齐玄览等开源应用——config 移除 feature.app（navigationStyle=custom 致状态栏白底白字不可见、无原生导航栏/返回键，悬浮胶囊遮挡搜索区）；内嵌（桌面/移动）统一隐藏自绘顶栏避免双层，行内设置按钮，版本号状态栏常显；废弃 0.8.3/0.8.5 自绘顶栏避让方案，独立浏览器仍保留自绘顶栏。
// v0.8.8：安全加固——关闭 TCP 直连入口（仅保留统一网关 unix socket），业务接口增加网关用户鉴权；设置/扫描/性能采样停止要求管理员权限。
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"fnsearch/internal/api"
	"fnsearch/internal/config"
	"fnsearch/internal/metrics"
	"fnsearch/internal/model"
	"fnsearch/internal/monitor"
	"fnsearch/internal/progress"
	"fnsearch/internal/reconcile"
	"fnsearch/internal/scanner"
	"fnsearch/internal/settings"
	sqlitestore "fnsearch/internal/store/sqlite"
)

func main() {
	cfg, err := config.FromArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st := sqlitestore.New()
	st.Logf = log.Printf // 紧凑化迁移等耗时操作的进度日志
	if err := st.Open(cfg.DB); err != nil {
		log.Fatalf("打开索引库失败: %v", err)
	}

	files, dirs, _ := st.Count()

	// 运行时设置：库中已有则沿用；首次启动由命令行推导初始值并落库。
	set0, found := settings.Load(st)
	if !found {
		set0 = settings.InitialFromConfig(cfg.ReconcileAt, cfg.Exclude, cfg.Roots)
		if err := settings.Save(st, set0); err != nil {
			log.Fatalf("初始设置落库失败: %v", err)
		}
		log.Printf("[settings] 首次启动，初始设置已落库（调度 %s，索引目录 %d 个）", settings.Summary(set0.Sched), len(set0.Roots))
	} else if settings.ShouldBackfillRoots(set0, cfg.Roots, files+dirs) {
		// 旧库迁移及未授权首启补救：检测到授权目录后自动回填；用户主动清空不覆盖。
		set0.Roots = settings.NormalizeRoots(cfg.Roots)
		if err := settings.Save(st, set0); err != nil {
			log.Fatalf("索引目录迁移落库失败: %v", err)
		}
		log.Printf("[settings] 检测到授权目录，索引目录已自动回填 %d 个（可在设置中修改）", len(set0.Roots))
	}
	// 索引根以设置为准（命令行仅作首次预填/授权回填）；用户可在设置「索引目录」页增删
	effRoots := set0.Roots
	var current atomic.Pointer[settings.Settings]
	current.Store(&set0)

	log.Printf("启动：库=%s 根=%v 排除=%v｜当前索引 %d 文件 / %d 目录｜调度 %s",
		cfg.DB, effRoots, settings.MergeExclude(set0.Exclude), files, dirs, settings.Summary(set0.Sched))

	prog := progress.New()
	ch := make(chan []model.Change, 64)

	// 落库 worker：三个采集通道共用；每次成功落库刷新「最近索引时间」
	var applyWG sync.WaitGroup
	applyWG.Add(1)
	go func() {
		defer applyWG.Done()
		for batch := range ch {
			t0 := time.Now()
			if err := st.Apply(batch); err != nil {
				log.Printf("[store] 落库失败: %v", err)
				continue
			}
			prog.SetCommit(time.Since(t0))
			prog.TouchIndex()
		}
	}()

	sc := scanner.New(effRoots, settings.MergeExclude(set0.Exclude))
	sc.OnProgress = prog.SetProgress
	var prodWG sync.WaitGroup

	// 1) 启动全量（与定时/手动扫描互斥）
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		if len(effRoots) == 0 {
			log.Printf("[scan] 无可索引目录，跳过启动全量（在设置「索引目录」中添加后自动开始）")
			return
		}
		if !prog.Begin("startup") {
			return
		}
		start := time.Now()
		var scanned int
		err := sc.Run(ctx, func(b []model.Change) error {
			scanned += len(b)
			select {
			case ch <- b:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err != nil {
			log.Printf("[scan] 全量中止: %v", err)
			prog.End("startup", time.Since(start), scanned, 0, 0, 0, false)
		} else {
			log.Printf("[scan] 全量完成，耗时 %s", time.Since(start).Round(time.Millisecond))
			prog.End("startup", time.Since(start), scanned, 0, 0, 0, true)
		}
	}()

	// 2) 实时增量
	mon, merr := monitor.New(effRoots, sc.Excluded, ch)
	if merr != nil {
		log.Fatalf("fsnotify 初始化失败: %v", merr)
	}
	mon.OnEvent = prog.Event
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		if err := mon.Run(ctx); err != nil {
			log.Printf("[monitor] 退出: %v", err)
		}
	}()

	// 3) 定时全量 diff（频率来自设置，保存后经 Reset 热重算）
	rc := &reconcile.Loop{
		Scanner: sc,
		Store:   st,
		Sched:   func() settings.Sched { return current.Load().Sched },
		Reset:   make(chan struct{}, 1),
		Prog:    prog,
	}
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		rc.Run(ctx)
	}()

	// 设置保存：校验 → 落库 → 热生效（索引根/排除表/watch/调度）；
	// 排除或索引根变更触发一次 diff：清理移除内容、补扫新增目录
	saveSettings := func(ns settings.Settings) error {
		ns.Roots = settings.NormalizeRoots(ns.Roots)
		if err := ns.Validate(); err != nil {
			return err
		}
		old := current.Load()
		rootsChanged := !sameStrings(old.Roots, ns.Roots)
		// 只有实际修改目录列表才视为用户主动设置；保存其他设置不应锁死空目录回填。
		ns.RootsUserSet = old.RootsUserSet || rootsChanged
		if err := settings.Save(st, ns); err != nil {
			return err
		}
		current.Store(&ns)
		if rootsChanged {
			sc.SetRoots(ns.Roots)
			mon.SetRoots(ns.Roots)
		}
		sc.SetExclude(settings.MergeExclude(ns.Exclude))
		mon.RefreshWatches()
		select {
		case rc.Reset <- struct{}{}:
		default:
		}
		if rootsChanged {
			if len(ns.Roots) == 0 {
				log.Printf("[settings] 索引目录已清空：暂停索引，保留已有数据")
			} else {
				log.Printf("[settings] 索引目录变更（%d 个），触发补扫/清理 diff", len(ns.Roots))
				if err := rc.RunOnce(ctx, "roots-change"); err != nil {
					log.Printf("[settings] 目录变更扫描未启动：%v（下次定时对账会补齐）", err)
				}
			}
		}
		if !sameStrings(old.Exclude, ns.Exclude) {
			log.Printf("[settings] 排除规则变更，触发索引清理 diff")
			if err := rc.RunOnce(ctx, "exclude-cleanup"); err != nil {
				log.Printf("[settings] 清理扫描未启动：%v", err)
			}
		}
		log.Printf("[settings] 已保存并热生效（调度 %s，索引目录 %d 个，自定义排除 %d 条）", settings.Summary(ns.Sched), len(ns.Roots), len(ns.Exclude))
		return nil
	}

	// 性能监控采样器：仅前端性能页轮询期间运行（Ensure），离开即 Stop；租约兜底。
	dbDir := filepath.Dir(cfg.DB)
	sampler := metrics.NewSampler(
		func() []metrics.Target {
			ts := []metrics.Target{{Dir: dbDir, Use: "索引库"}}
			for _, rt := range sc.Roots() {
				ts = append(ts, metrics.Target{Dir: rt, Use: "扫描根"})
			}
			return ts
		},
		func() metrics.Index {
			v := prog.Snapshot()
			var dbBytes int64
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if fi, serr := os.Stat(cfg.DB + suffix); serr == nil {
					dbBytes += fi.Size()
				}
			}
			return metrics.Index{
				QueueBatches: len(ch),
				CommitMs:     prog.CommitMs(),
				DBBytes:      dbBytes,
				ScanSpeed:    v.Speed,
				Scanning:     v.State == "scanning",
			}
		},
	)

	// HTTP：TCP 与 unix socket 共用同一 Handler
	handler := (&api.Server{
		Store:        st,
		Started:      time.Now(),
		DBPath:       cfg.DB,
		Prog:         prog,
		Settings:     func() settings.Settings { return *current.Load() },
		SaveSettings: saveSettings,
		Scan:         func(mode string) error { return rc.RunOnce(ctx, mode) },
		Watches:      mon.WatchCount,
		Roots:        sc.Roots,
		Metrics:      sampler,
	}).Handler()

	if cfg.Addr != "" {
		ln, lerr := net.Listen("tcp", cfg.Addr)
		if lerr != nil {
			log.Fatalf("TCP 监听失败 %s: %v", cfg.Addr, lerr)
		}
		go func() {
			log.Printf("TCP 监听 %s", cfg.Addr)
			srv := &http.Server{Handler: handler}
			if e := srv.Serve(ln); e != nil && e != http.ErrServerClosed {
				log.Printf("[tcp] %v", e)
			}
		}()
	}

	if cfg.Sock != "" { // fnOS 统一网关入口（同域 HTTPS 转发，避免混合内容拦截）
		_ = os.Remove(cfg.Sock) // 上次退出的残留 socket
		ln, lerr := net.Listen("unix", cfg.Sock)
		if lerr != nil {
			// 不致命：TCP 直连仍可用，网关入口失效时留排查线索
			log.Printf("[sock] unix socket 监听失败 %s: %v（TCP 入口不受影响）", cfg.Sock, lerr)
		} else {
			// 网关进程与应用用户不同，socket 需对网关可写；会话校验由网关负责
			_ = os.Chmod(cfg.Sock, 0o777)
			go func() {
				log.Printf("unix socket 监听 %s", cfg.Sock)
				srv := &http.Server{Handler: handler}
				if e := srv.Serve(ln); e != nil && e != http.ErrServerClosed {
					log.Printf("[sock] %v", e)
				}
			}()
		}
	}

	<-ctx.Done()
	log.Printf("收到退出信号，收尾中…")
	sampler.Stop()
	prodWG.Wait() // 三个采集通道退出
	close(ch)     // 落库 worker 收尾
	applyWG.Wait()
	_ = os.Remove(cfg.Sock)
	log.Printf("已退出")
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
