package scanner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"

	"fnsearch/internal/fsutil"
	"fnsearch/internal/model"
)

// Scanner 启动全量与每日对账共用的遍历器。
// v1 为单线程 WalkDir（SSD 上百万级约 10–30s）；目录并行池列为 v1.1，见 SPEC.md §8。
type Scanner struct {
	Roots   []string
	Exclude []string
}

func New(roots, exclude []string) *Scanner {
	return &Scanner{Roots: roots, Exclude: exclude}
}

// Excluded 排除判定，供 monitor 复用。三种规则形态：
//  1. 以 '*' 结尾 → 目录前缀（'/vol1/a/*' 排除 a 自身与整个子树，保留结尾分隔符）；
//  2. 含路径分隔符 → filepath.Match glob（对完整路径）；
//  3. 其余 → 按名称精确匹配（fnOS 系统目录名：@appcenter、.@#local、lost+found 等）。
func (s *Scanner) Excluded(path string) bool {
	p := filepath.Clean(path)
	base := filepath.Base(p)
	for _, ex := range s.Exclude {
		e := strings.TrimSpace(ex)
		if e == "" {
			continue
		}
		if strings.HasSuffix(e, "*") {
			prefix := strings.TrimSuffix(e, "*")
			if prefix != "" && strings.HasPrefix(p+string(filepath.Separator), prefix) {
				return true
			}
			continue
		}
		if strings.ContainsRune(e, '/') || strings.ContainsRune(e, '\\') {
			if ok, _ := filepath.Match(e, p); ok {
				return true
			}
			continue
		}
		if base == e || p == e {
			return true
		}
	}
	return false
}

// Run 执行一次全量遍历，按批产出 OpUpsert 事件。
// emit 返回 error 时中止；ctx 取消时干净停止。
// 根自身的文件系统之外（st_dev 变化：云盘/网络挂载点）一律跳过，防止网络 IO 拖垮扫描。
func (s *Scanner) Run(ctx context.Context, emit func([]model.Change) error) error {
	var batch []model.Change
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := emit(batch); err != nil {
			return err
		}
		batch = nil
		return nil
	}
	rootDevs := make(map[string]uint64, len(s.Roots))
	var currentRoot string
	walk := func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 读失败：跳过该目录内容，不中止全量
		}
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if s.Excluded(p) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d == nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // 软链不入索引
		}
		isDir := d.IsDir()
		if isDir {
			if p != currentRoot { // 挂载点检测：跨设备目录整树跳过
				info, ierr := d.Info()
				if ierr == nil {
					if dev := fsutil.InfoDev(info); dev != 0 && rootDevs[currentRoot] != 0 && dev != rootDevs[currentRoot] {
						log.Printf("[scan] 跳过挂载点（跨文件系统）：%s", p)
						return fs.SkipDir
					}
				}
			}
		}
		if !isDir && !d.Type().IsRegular() {
			return nil // socket/设备等跳过
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		var sz int64
		if !isDir {
			sz = info.Size()
		}
		batch = append(batch, model.Change{
			Op:     model.OpUpsert,
			Path:   p,
			Name:   d.Name(),
			Parent: filepath.Dir(p),
			IsDir:  isDir,
			Size:   sz,
			Mtime:  info.ModTime().Unix(),
		})
		if len(batch) >= 512 {
			if err := flush(); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range s.Roots {
		root := filepath.Clean(r)
		if s.Excluded(root) {
			continue
		}
		dev, derr := fsutil.DevOf(root)
		if derr != nil {
			log.Printf("[scan] 根不可读 %s: %v", root, derr)
			continue
		}
		currentRoot = root
		rootDevs[root] = dev
		if err := filepath.WalkDir(root, walk); err != nil {
			if errors.Is(err, fs.SkipAll) {
				return flush() // ctx 取消：收尾已积攒批次
			}
			return fmt.Errorf("遍历 %s: %w", root, err)
		}
	}
	return flush()
}
