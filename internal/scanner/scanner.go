package scanner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"

	"fnsearch/internal/fsutil"
	"fnsearch/internal/model"
)

// scanBatchSize 兼顾事务吞吐、内存与进度刷新；20 万行实测较 512 行批次再提速约 38%。
const scanBatchSize = 2048

// Scanner 启动全量与每日对账共用的遍历器。
// v0.0 为单线程 WalkDir（SSD 上百万级约 10–30s）；目录并行池列为 v0.1，见 SPEC.md §8。
// 排除表与索引根均支持热更新（原子替换）；monitor 复用 Excluded 方法值，自动跟随。
type Scanner struct {
	roots   atomic.Pointer[[]string]
	exclude atomic.Pointer[[]string]
	remote  fsutil.RemoteFS // 云盘/网络盘判定（按 fstype，dev 缓存）
	// OnProgress 可选进度回调：每批 flush 后上报累计文件/目录数与当前目录。
	OnProgress func(files, dirs int64, cur string)
}

func New(roots, exclude []string) *Scanner {
	s := &Scanner{}
	s.SetRoots(roots)
	s.SetExclude(exclude)
	return s
}

// SetRoots 原子替换索引根（设置保存时热生效，v0.5）。
func (s *Scanner) SetRoots(roots []string) { s.roots.Store(&roots) }

// Roots 当前索引根快照。
func (s *Scanner) Roots() []string { return *s.roots.Load() }

// SetExclude 原子替换排除表（设置保存时热生效）。
func (s *Scanner) SetExclude(list []string) { s.exclude.Store(&list) }

// Excluded 排除判定，供 monitor 复用。三种规则形态：
//  1. 以 '*' 结尾 → 目录前缀（'/vol1/a/*' 排除 a 自身与整个子树，保留结尾分隔符）；
//  2. 含路径分隔符 → filepath.Match glob（对完整路径）；
//  3. 其余 → 按名称精确匹配（fnOS 系统目录名：@appcenter、.@#local、lost+found 等）。
//
// 自身与各级祖先目录逐级判定：目录命中即整树排除（与 WalkDir SkipDir 语义一致）。
// 实时事件的路径是文件自身；排除热更新后被保留 watch 的目录内事件，
// 必须靠祖先判定拦截（v0.3 修复：仅查 basename 会漏掉子树内文件事件）。
func (s *Scanner) Excluded(path string) bool {
	list := *s.exclude.Load()
	p := filepath.Clean(path)
	for {
		if excludedOne(p, list) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

// excludedOne 单路径判定（不含祖先）。
func excludedOne(p string, list []string) bool {
	base := filepath.Base(p)
	for _, ex := range list {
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
// 根之下的云盘/网络挂载点（按文件系统类型判定，v0.4.1）一律跳过，防网络 IO 拖垮扫描；
// btrfs 子卷（fnOS 用户目录，st_dev 与父卷不同）属本地盘，正常遍历。
// Roots 为空时直接返回（未授权场景：不产出事件，也不报错）。
func (s *Scanner) Run(ctx context.Context, emit func([]model.Change) error) error {
	var batch []model.Change
	var nFiles, nDirs int64
	var curDir string
	report := func() {
		if s.OnProgress != nil {
			s.OnProgress(nFiles, nDirs, curDir)
		}
	}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := emit(batch); err != nil {
			return err
		}
		batch = nil
		report()
		return nil
	}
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
			if p != currentRoot { // 挂载点检测：云盘/网络文件系统整树跳过（根自身是用户显式选择，不判）
				info, ierr := d.Info()
				if ierr == nil && s.remote.IsRemote(p, fsutil.InfoDev(info)) {
					log.Printf("[scan] 跳过挂载点（云盘/网络盘）：%s", p)
					return fs.SkipDir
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
		if isDir {
			nDirs++
			curDir = p
		} else {
			nFiles++
		}
		if len(batch) >= scanBatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range s.Roots() {
		root := filepath.Clean(r)
		if s.Excluded(root) {
			continue
		}
		if _, derr := fsutil.DevOf(root); derr != nil {
			log.Printf("[scan] 根不可读 %s: %v", root, derr)
			continue
		}
		currentRoot = root
		if err := filepath.WalkDir(root, walk); err != nil {
			if errors.Is(err, fs.SkipAll) {
				err := flush() // ctx 取消：收尾已积攒批次
				report()
				return err
			}
			return fmt.Errorf("遍历 %s: %w", root, err)
		}
	}
	err := flush()
	report()
	return err
}
