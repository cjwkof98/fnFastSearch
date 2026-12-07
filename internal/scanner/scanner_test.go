package scanner_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"fnsearch/internal/model"
	"fnsearch/internal/scanner"
)

func mustMk(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func collect(t *testing.T, sc *scanner.Scanner) map[string]model.Change {
	t.Helper()
	got := map[string]model.Change{}
	err := sc.Run(context.Background(), func(batch []model.Change) error {
		for _, ch := range batch {
			got[ch.Path] = ch
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	return got
}

func TestScanTreeAndExclude(t *testing.T) {
	root := t.TempDir()
	mustMk(t, filepath.Join(root, "docs"))
	mustWrite(t, filepath.Join(root, "docs", "a.txt"), 10)
	mustWrite(t, filepath.Join(root, "docs", "b.md"), 20)
	mustMk(t, filepath.Join(root, "skip")) // 前缀规则排除整个子树（含目录自身）
	mustWrite(t, filepath.Join(root, "skip", "c.log"), 5)
	mustWrite(t, filepath.Join(root, "e.bin"), 100)

	skipRule := filepath.Join(root, "skip") + string(filepath.Separator) + "*"
	mdRule := filepath.Join(root, "docs", "*.md") // glob：docs 目录下的 .md
	sc := scanner.New([]string{root}, []string{skipRule, mdRule})
	got := collect(t, sc)

	expect := []string{
		root,
		filepath.Join(root, "docs"),
		filepath.Join(root, "docs", "a.txt"),
		filepath.Join(root, "e.bin"),
	}
	var gotPaths []string
	for p := range got {
		gotPaths = append(gotPaths, p)
	}
	sort.Strings(gotPaths)
	sort.Strings(expect)
	if strings.Join(gotPaths, "|") != strings.Join(expect, "|") {
		t.Errorf("扫描结果不符:\n期望 %v\n实际 %v", expect, gotPaths)
	}

	// 字段正确性抽查
	a := got[filepath.Join(root, "docs", "a.txt")]
	if a.IsDir || a.Size != 10 || a.Mtime == 0 || a.Name != "a.txt" || a.Parent != filepath.Join(root, "docs") {
		t.Errorf("a.txt 字段异常: %+v", a)
	}
	d := got[root]
	if !d.IsDir || d.Name != filepath.Base(root) {
		t.Errorf("根目录条目异常: %+v", d)
	}
}

func TestExcludedPrefixSemantics(t *testing.T) {
	// /a/snap* 规则不得误伤 /a/snapshot2（前缀带分隔符）
	base := "/a"
	if filepath.Separator == '\\' {
		base = filepath.Join(string(filepath.Separator), "a")
	}
	rule := filepath.Join(base, "snap") + string(filepath.Separator) + "*"
	sc := scanner.New([]string{base}, []string{rule})
	if !sc.Excluded(filepath.Join(base, "snap")) {
		t.Errorf("目录自身应被排除")
	}
	if !sc.Excluded(filepath.Join(base, "snap", "x.log")) {
		t.Errorf("子树内应被排除")
	}
	if sc.Excluded(filepath.Join(base, "snapshot2", "y.log")) {
		t.Errorf("同名前缀目录不应被误伤")
	}
}

func TestExcludedAncestorSemantics(t *testing.T) {
	// v0.3 回归：名称规则命中祖先目录时，子树内文件（实时事件路径）同样必须被排除。
	// 场景：排除热更新后旧 watch 保留，目录内文件事件的 basename 不等于规则名。
	sc := scanner.New([]string{filepath.Join(string(filepath.Separator), "vol1", "1000")}, []string{"skipme"})
	root := filepath.Join(string(filepath.Separator), "vol1", "1000")
	if !sc.Excluded(filepath.Join(root, "skipme")) {
		t.Errorf("目录自身应被排除")
	}
	if !sc.Excluded(filepath.Join(root, "skipme", "a.txt")) {
		t.Errorf("排除目录内文件事件应被排除")
	}
	if !sc.Excluded(filepath.Join(root, "skipme", "deep", "b.txt")) {
		t.Errorf("排除目录深层文件事件应被排除")
	}
	if sc.Excluded(filepath.Join(root, "docs", "a.txt")) {
		t.Errorf("无关路径不应被排除")
	}

	// glob 规则命中祖先目录 → 深层文件同样排除（WalkDir SkipDir 语义一致）
	dockerRule := filepath.Join(root, "docker") + string(filepath.Separator) + "*"
	sc2 := scanner.New([]string{root}, []string{dockerRule})
	if !sc2.Excluded(filepath.Join(root, "docker", "sub", "x.txt")) {
		t.Errorf("glob 排除目录的深层文件应被排除")
	}
	if sc2.Excluded(filepath.Join(root, "docker2", "x.txt")) {
		t.Errorf("glob 不应误伤同名前缀目录")
	}
}

func TestSetExcludeHotSwap(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "vol1", "1000")
	sc := scanner.New([]string{root}, nil)
	if sc.Excluded(filepath.Join(root, "skipme", "a.txt")) {
		t.Errorf("无规则时不应排除")
	}
	sc.SetExclude([]string{"skipme"})
	if !sc.Excluded(filepath.Join(root, "skipme", "a.txt")) {
		t.Errorf("热更新后应立即排除")
	}
	sc.SetExclude(nil)
	if sc.Excluded(filepath.Join(root, "skipme", "a.txt")) {
		t.Errorf("清空规则后应恢复")
	}
}

// TestRunEmptyRoots v0.4.1：未授权（roots 为空）时 Run 干净返回，不产出事件、不报错。
func TestRunEmptyRoots(t *testing.T) {
	sc := scanner.New(nil, nil)
	n := 0
	err := sc.Run(context.Background(), func(batch []model.Change) error {
		n += len(batch)
		return nil
	})
	if err != nil {
		t.Fatalf("空 roots 不应报错: %v", err)
	}
	if n != 0 {
		t.Errorf("空 roots 不应产出事件，实际 %d", n)
	}
}

// TestSetRootsHotSwap v0.5：索引根热替换后，下一次扫描只走新根。
func TestSetRootsHotSwap(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(a, "ina.txt"), 1)
	mustWrite(t, filepath.Join(b, "inb.txt"), 1)
	sc := scanner.New([]string{a}, nil)
	got := collect(t, sc)
	if _, ok := got[filepath.Join(a, "ina.txt")]; !ok {
		t.Fatal("首扫应含 A 根文件")
	}
	sc.SetRoots([]string{b})
	got = collect(t, sc)
	if _, ok := got[filepath.Join(b, "inb.txt")]; !ok {
		t.Error("热替换后应含 B 根文件")
	}
	if _, ok := got[filepath.Join(a, "ina.txt")]; ok {
		t.Error("热替换后不应再扫 A 根")
	}
	if len(sc.Roots()) != 1 || sc.Roots()[0] != b {
		t.Errorf("Roots() 快照不符: %v", sc.Roots())
	}
}
