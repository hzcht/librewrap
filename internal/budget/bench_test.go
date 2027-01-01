package budget

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func benchmarkGuard(b *testing.B, budgets int) *Guard {
	b.Helper()
	cfgs := make(map[string]BudgetConfig, budgets)
	for i := 0; i < budgets; i++ {
		cfgs[fmt.Sprintf("b%d", i)] = BudgetConfig{
			DailyLimit:   1e9,
			MonthlyLimit: 1e12,
			DayBoundary:  "utc",
			HardStop:     true,
		}
	}
	g, err := New(Options{
		StoragePath: filepath.Join(b.TempDir(), "usage.json"),
		Currency:    "RUB",
		Budgets:     cfgs,
	})
	if err != nil {
		b.Fatal(err)
	}
	fixed := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return fixed }
	for i := 0; i < budgets; i++ {
		name := fmt.Sprintf("b%d", i)
		g.ledger.Budgets[name] = &namedLedger{
			Day:   dayLedger{Key: "2026-12-29", Spent: toUnits(1.5)},
			Month: monthLedger{Key: "2026-12", Spent: toUnits(12.5)},
		}
	}
	return g
}

func BenchmarkReserveCommitNamed(b *testing.B) {
	g := benchmarkGuard(b, 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := fmt.Sprintf("r%d", i)
		ok, err := g.ReserveNamed("b0", id, 0.5)
		if err != nil || !ok {
			b.Fatalf("reserve ok=%v err=%v", ok, err)
		}
		if err := g.CommitNamed("b0", id, 0.5, 0.25); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNamedStatuses(b *testing.B) {
	g := benchmarkGuard(b, 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(g.NamedStatuses()) != 20 {
			b.Fatal("unexpected status count")
		}
	}
}
