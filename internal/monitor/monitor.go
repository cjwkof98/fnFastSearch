package monitor

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"

	"fnsearch/internal/fsutil"
	"fnsearch/internal/model"
)

// Monitor 实时增量通道：fsnotify 按目录挂 watch。
// 目录新建 → 补挂 watch + 子树补扫（改名/移动进来的树没有历史事件，必须补扫）；
// 删除/改名 → 发 OpRemove，由 store 级联删子树；重命名的新名走 Create 事件补齐。
// 500ms 批量落库；对账兜住丢事件（见 reconcile）。
type Monitor struct {
	roots   []string
	exclude func(string) bool
	w       *fsnotify.Watcher
	out     chan<- []model.Change
	buf     []model.Change
}

func New(roots []string, excluded func(string) bool, out chan<- []model.Change) (*Monitor, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &Monitor{roots: roots, exclude: excluded, w: w, out: out}, nil
}

// Run 单 goroutine 消费事件（buf 无并发，不加锁）。
func (m *Monitor) Run(ctx context.Context) error {
	for _, r := range m.roots {
		m.watchTree(filepath.Clean(r))
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-m.w.Errors:
			if !ok {
				return nil
			}
			log.Printf("[monitor] fsnotify 错误: %v", err)
		case ev, ok := <-m.w.Events:
			if !ok {
				return nil
			}
			m.handle(ev)
		case <-ticker.C:
			m.flush()
		}
	}
}

func (m *Monitor) handle(ev fsnotify.Event) {
	p := filepath.Clean(ev.Name)
	if m.exclude != nil && m.exclude(p) {
		return
	}
	switch {
	case ev.Op&fsnotify.Chmod != 0:
		return
	case ev.Op&fsnotify.Remove != 0, ev.Op&fsnotify.Rename != 0:
		// Rename 是旧名事件；新名由后续 Create 事件补上
		m.buf = append(m.buf, model.Change{Op: model.OpRemove, Path: p})
	default: // Create / Write
		st, err := os.Lstat(p)
		if err != nil {
			return // 与删除竞态：丢弃
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return
		}
		isDir := st.IsDir()
		if isDir && ev.Op&fsnotify.Create != 0 {
			m.watchTree(p)
			m.scanSubtree(p)
		}
		var sz int64
		if !isDir {
			sz = st.Size()
		}
		m.buf = append(m.buf, model.Change{
			Op:     model.OpUpsert,
			Path:   p,
			Name:   filepath.Base(p),
			Parent: filepath.Dir(p),
			IsDir:  isDir,
			Size:   sz,
			Mtime:  st.ModTime().Unix(),
		})
		m.flush() // 立刻下发，search 页面秒级可见
	}
}

func (m *Monitor) flush() {
	if len(m.buf) == 0 {
		return
	}
	b := m.buf
	m.buf = nil
	m.out <- b // 由 apply worker 消费到通道关闭为止
}

// watchTree 递归补挂目录 watch（仅目录；跨文件系统的挂载点跳过，防云盘 fuse 拖垮）。
func (m *Monitor) watchTree(root string) {
	rootDev, _ := fsutil.DevOf(root)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if m.exclude != nil && m.exclude(p) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d != nil && d.IsDir() {
			if p != root {
				if info, ierr := d.Info(); ierr == nil {
					if dev := fsutil.InfoDev(info); dev != 0 && rootDev != 0 && dev != rootDev {
						return fs.SkipDir // 挂载点不挂 watch
					}
				}
			}
			if err := m.w.Add(p); err != nil {
				log.Printf("[monitor] watch 失败 %s: %v", p, err)
			}
		}
		return nil
	})
}

// scanSubtree 新目录整树补扫，产出该树全部 OpUpsert。
// TODO(v1.1)：特大树（如改名进来的 TB 级目录）应交由 scanner 并行池；当前仅单线程。
func (m *Monitor) scanSubtree(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if m.exclude != nil && m.exclude(p) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d == nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		isDir := d.IsDir()
		if !isDir && !d.Type().IsRegular() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		var sz int64
		if !isDir {
			sz = info.Size()
		}
		m.buf = append(m.buf, model.Change{
			Op:     model.OpUpsert,
			Path:   p,
			Name:   d.Name(),
			Parent: filepath.Dir(p),
			IsDir:  isDir,
			Size:   sz,
			Mtime:  info.ModTime().Unix(),
		})
		return nil
	})
}
