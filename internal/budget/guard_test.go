package budget

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestGuard(t *testing.T, daily, monthly float64) *Guard {
	t.Helper()
	g, err := New(Options{
		StoragePath:  filepath.Join(t.TempDir(), "data", "usage.json"),
		Currency:     "RUB",
		DailyLimit:   daily,
		MonthlyLimit: monthly,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

func TestReserveAndCommitPersist(t *testing.T) {
	g := newTestGuard(t, 1.0, 10.0)
	if !g.Reserve(0.6) {
		t.Fatal("reserve within limit failed")
	}
	if g.Reserve(0.5) {
		t.Fatal("reserve exceeding limit must fail")
	}
	if err := g.Commit(0.6, 0.25); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if g.Reserve(0.8) {
		t.Fatal("reserve after commit exceeding limit must fail")
	}
	if !g.Reserve(0.7) {
		t.Fatal("reserve within remaining limit failed")
	}

	g2, err := New(Options{
		StoragePath:  g.path,
		Currency:     "RUB",
		DailyLimit:   1.0,
		MonthlyLimit: 10.0,
	})
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	st := g2.Status()
	if st.SpentToday != 0.25 || st.SpentMonth != 0.25 {
		t.Fatalf("persisted spent = %+v", st)
	}
}

func TestReserveConcurrentNoOverspend(t *testing.T) {
	g := newTestGuard(t, 1.0, 10.0)
	var okCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g.Reserve(0.4) {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := okCount.Load(); got != 2 {
		t.Fatalf("successful reservations = %d, want 2", got)
	}
	st := g.Status()
	if st.Reserved > 1.0+1e-9 {
		t.Fatalf("reserved = %v exceeds daily limit", st.Reserved)
	}
}

func TestCommitActualThenDeny(t *testing.T) {
	g := newTestGuard(t, 1.0, 10.0)
	if !g.Reserve(0.5) {
		t.Fatal("reserve failed")
	}
	if err := g.Commit(0.5, 1.2); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if g.Reserve(0.01) {
		t.Fatal("expected deny after actual spend exceeded limit")
	}
	if g.Status().Reserved != 0 {
		t.Fatalf("reserved should be released")
	}
}
