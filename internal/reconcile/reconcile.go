package reconcile

import (
	"context"
	"errors"
	"log"
	"time"

	"fnsearch/internal/model"
	"fnsearch/internal/progress"
	"fnsearch/internal/scanner"
	"fnsearch/internal/settings"
	"fnsearch/internal/store"
)

// ErrBusy 已有扫描在跑（启动全量/定时/手动互斥），调用方据此回 409 或跳过本轮。
var ErrBusy = errors.New("已有扫描进行中")

// ErrNoRoots 无可索引目录（fnOS 未授权且推导为空）。此时必须跳过 diff：
// 空扫描结果会把 Store.Reconcile 的「删陈旧」变成清空全部索引（v0.4.1）。
var ErrNoRoots = errors.New("未找到可索引目录：请先在 fnOS 应用设置中授权目录，授权后应用会自动重启并开始索引")

// Loop 全量扫描（diff 对账）调度与执行入口。
// 语义：全量重扫 → store.Reconcile diff（删陈旧、落变更），不清库重建；
// 作用：兜住 inotify 丢事件、修正漂移，兼作排除规则变更后的命中清理。
// 调度频率由 settings.Sched 决定（每小时/每天/每周/每月），设置保存后经 Reset 热重算。
type Loop struct {
	Scanner *scanner.Scanner
	Store   store.Store
	Sched   func() settings.Sched // 读当前调度设置
	Reset   chan struct{}         // 容量 1：设置变更后通知重算下次触发
	Prog    *progress.Tracker
}

// Run 调度循环：到点触发 RunOnce；设置停用期间等待 Reset 或退出。
func (l *Loop) Run(ctx context.Context) {
	for {
		sc := l.Sched()
		fire, ok := settings.NextFire(sc, time.Now())
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-l.Reset:
			}
			continue
		}
		timer := time.NewTimer(time.Until(fire))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-l.Reset:
			timer.Stop()
			continue // 设置变更：重算下次触发
		case <-timer.C:
		}
		if err := l.RunOnce(ctx, "scheduled"); err != nil {
			log.Printf("[reconcile] 本轮跳过：%v", err)
		}
	}
}

// RunOnce 同步抢占扫描态（Busy 立即返回），异步执行全量 diff。
// mode: scheduled / manual-full / manual-reconcile / exclude-cleanup。
func (l *Loop) RunOnce(ctx context.Context, mode string) error {
	if len(l.Scanner.Roots()) == 0 {
		return ErrNoRoots // 空 roots 不做 diff，保护已有索引
	}
	if !l.Prog.Begin(mode) {
		return ErrBusy
	}
	go func() {
		start := time.Now()
		var fresh []model.Entry
		var scanned int
		err := l.Scanner.Run(ctx, func(batch []model.Change) error {
			for _, ch := range batch {
				if ch.Op == model.OpUpsert {
					fresh = append(fresh, ch.ToEntry())
					scanned++
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("[reconcile] 全量扫描失败: %v", err)
			l.Prog.End(mode, time.Since(start), scanned, 0, 0, 0, false)
			return
		}
		sum, err := l.Store.Reconcile(fresh)
		if err != nil {
			log.Printf("[reconcile] 落库失败: %v", err)
			l.Prog.End(mode, time.Since(start), scanned, 0, 0, 0, false)
			return
		}
		l.Prog.TouchIndex()
		_ = l.Store.SetMeta("last_reconcile", time.Now().Format(time.RFC3339))
		l.Prog.End(mode, time.Since(start), sum.Scanned, sum.Added, sum.Deleted, sum.Changed, true)
		log.Printf("[reconcile] 完成（%s）：扫描 %d，落库 %d，删除 %d，耗时 %s",
			mode, sum.Scanned, sum.Upserted, sum.Deleted, time.Since(start).Round(time.Millisecond))
	}()
	return nil
}
