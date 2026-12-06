// fnsearch：飞牛 fnOS 文件名秒搜工具（行为规格源自 FSearch，代码从零实现）。
// 数据流向：扫描/监听/对账 → chan Change → apply worker → SQLite；
// 查询：TCP / unix socket → /api/search → query.Parse → Store.Search。
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"fnsearch/internal/api"
	"fnsearch/internal/config"
	"fnsearch/internal/model"
	"fnsearch/internal/monitor"
	"fnsearch/internal/reconcile"
	"fnsearch/internal/scanner"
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
	if err := st.Open(cfg.DB); err != nil {
		log.Fatalf("打开索引库失败: %v", err)
	}
	files, dirs, _ := st.Count()
	log.Printf("启动：库=%s 根=%v 排除=%v｜当前索引 %d 文件 / %d 目录", cfg.DB, cfg.Roots, cfg.Exclude, files, dirs)

	ch := make(chan []model.Change, 64)

	// 落库 worker：三个采集通道共用
	var applyWG sync.WaitGroup
	applyWG.Add(1)
	go func() {
		defer applyWG.Done()
		for batch := range ch {
			if err := st.Apply(batch); err != nil {
				log.Printf("[store] 落库失败: %v", err)
			}
		}
	}()

	sc := scanner.New(cfg.Roots, cfg.Exclude)
	var prodWG sync.WaitGroup

	// 1) 启动全量
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		start := time.Now()
		err := sc.Run(ctx, func(b []model.Change) error {
			select {
			case ch <- b:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err != nil {
			log.Printf("[scan] 全量中止: %v", err)
		} else {
			log.Printf("[scan] 全量完成，耗时 %s", time.Since(start).Round(time.Millisecond))
		}
	}()

	// 2) 实时增量
	mon, merr := monitor.New(cfg.Roots, sc.Excluded, ch)
	if merr != nil {
		log.Fatalf("fsnotify 初始化失败: %v", merr)
	}
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		if err := mon.Run(ctx); err != nil {
			log.Printf("[monitor] 退出: %v", err)
		}
	}()

	// 3) 每日对账
	rc := &reconcile.Loop{At: cfg.ReconcileAt, Scanner: sc, Store: st}
	prodWG.Add(1)
	go func() {
		defer prodWG.Done()
		rc.Run(ctx)
	}()

	// HTTP：TCP 与 unix socket 共用同一 Handler
	handler := (&api.Server{Store: st, Started: time.Now()}).Handler()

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

	if cfg.Sock != "" { // fnOS 网关入口
		_ = os.Remove(cfg.Sock) // 上次退出的残留 socket
		ln, lerr := net.Listen("unix", cfg.Sock)
		if lerr != nil {
			log.Fatalf("unix socket 监听失败 %s: %v", cfg.Sock, lerr)
		}
		go func() {
			log.Printf("unix socket 监听 %s", cfg.Sock)
			srv := &http.Server{Handler: handler}
			if e := srv.Serve(ln); e != nil && e != http.ErrServerClosed {
				log.Printf("[sock] %v", e)
			}
		}()
	}

	<-ctx.Done()
	log.Printf("收到退出信号，收尾中…")
	prodWG.Wait() // 三个采集通道退出
	close(ch)     // 落库 worker 收尾
	applyWG.Wait()
	_ = os.Remove(cfg.Sock)
	log.Printf("已退出")
}
