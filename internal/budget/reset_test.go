package budget

import (
	"path/filepath"
	"testing"
	"time"
)

func TestResetAfterNamedBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{
		StoragePath: path, Currency: "RUB",
		Budgets: map[string]BudgetConfig{
			"both":    {DailyLimit: 1, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
			"monthly": {MonthlyLimit: 1, DayBoundary: "utc", HardStop: true},
			"open":    {DayBoundary: "utc"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }

	if d, ok := g.ResetAfterNamed("both", 2); !ok || d != 12*time.Hour {
		t.Fatalf("daily reset = %v ok=%v, want 12h", d, ok)
	}
	if d, ok := g.ResetAfterNamed("both", 200); !ok || d != monthResetDuration(now) {
		t.Fatalf("monthly reset = %v ok=%v, want %v", d, ok, monthResetDuration(now))
	}
	if d, ok := g.ResetAfterNamed("monthly", 2); !ok || d != monthResetDuration(now) {
		t.Fatalf("monthly-only reset = %v ok=%v", d, ok)
	}
	if _, ok := g.ResetAfterNamed("open", 1); ok {
		t.Fatal("unlimited budget must not report a reset")
	}
	if _, ok := g.ResetAfterNamed("missing", 1); ok {
		t.Fatal("unknown budget must not report a reset")
	}
}

func monthResetDuration(now time.Time) time.Duration {
	next := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, now.Location())
	return next.Sub(now)
}
