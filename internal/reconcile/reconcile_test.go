package reconcile_test

import (
	"context"
	"errors"
	"testing"

	"fnsearch/internal/progress"
	"fnsearch/internal/reconcile"
	"fnsearch/internal/scanner"
)

// TestRunOnceNoRoots v0.4.1 核心回归：空 roots 必须拒绝 diff（否则清空全部索引），
// 返回 ErrNoRoots 且不占用扫描态（后续授权重启后仍可正常扫描）。
func TestRunOnceNoRoots(t *testing.T) {
	prog := progress.New()
	l := &reconcile.Loop{
		Scanner: scanner.New(nil, nil),
		Store:   nil, // 守卫生效时不应触碰 Store
		Prog:    prog,
	}
	err := l.RunOnce(context.Background(), "scheduled")
	if !errors.Is(err, reconcile.ErrNoRoots) {
		t.Fatalf("空 roots 应返回 ErrNoRoots，实际 %v", err)
	}
	if !prog.Begin("startup") {
		t.Errorf("ErrNoRoots 不应占用扫描态")
	}
}
