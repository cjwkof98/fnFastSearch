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
