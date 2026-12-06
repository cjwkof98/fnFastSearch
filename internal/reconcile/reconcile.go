package reconcile

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	"fnsearch/internal/model"
	"fnsearch/internal/scanner"
	"fnsearch/internal/store"
)

// Loop 每日低峰对账：全量重扫 → store.Reconcile diff。
// 作用：兜住 inotify 丢事件、修正批量改动期间的任何漂移。
type Loop struct {
	At      string // 触发时刻 "hh:mm"，默认 04:30
	Scanner *scanner.Scanner
	Store   store.Store
}

func (l *Loop) Run(ctx context.Context) {
	at := l.At
	if _, ok := nextFire(at); !ok {
		log.Printf("[reconcile] 时间格式错误 %q，退化为 04:30", at)
		at = "04:30"
	}
	for {
		fire, _ := nextFire(at) // 已校验，不再出错
		timer := time.NewTimer(time.Until(fire))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		l.fire(ctx)
	}
}

func (l *Loop) fire(ctx context.Context) {
	var fresh []model.Entry
	err := l.Scanner.Run(ctx, func(batch []model.Change) error {
		for _, ch := range batch {
			if ch.Op == model.OpUpsert {
				fresh = append(fresh, ch.ToEntry())
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("[reconcile] 全量扫描失败: %v", err)
		return
	}
	sum, err := l.Store.Reconcile(fresh)
	if err != nil {
		log.Printf("[reconcile] 落库失败: %v", err)
		return
	}
	_ = l.Store.SetMeta("last_reconcile", time.Now().Format(time.RFC3339))
	log.Printf("[reconcile] 完成：扫描 %d，落库 %d，删除 %d", sum.Scanned, sum.Upserted, sum.Deleted)
}

// nextFire 返回下一个触发时刻（今天或明天）。
func nextFire(at string) (time.Time, bool) {
	parts := strings.Split(strings.TrimSpace(at), ":")
	if len(parts) != 2 {
		return time.Time{}, false
	}
	h, err1 := strconv.Atoi(parts[0])
	mn, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || mn < 0 || mn > 59 {
		return time.Time{}, false
	}
	now := time.Now()
	fire := time.Date(now.Year(), now.Month(), now.Day(), h, mn, 0, 0, now.Location())
	if !fire.After(now) {
		fire = fire.AddDate(0, 0, 1)
	}
	return fire, true
}
