package budget

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNamedBudgetReserveCommitAndReconcile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{StoragePath: path, Currency: "RUB", DayBoundary: "utc", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 10, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := g.ReserveNamed("cheap", "r1", 4)
	if err != nil || !ok {
		t.Fatalf("reserve ok=%v err=%v", ok, err)
	}
	if ok, _ := g.ReserveNamed("cheap", "r2", 7); ok {
		t.Fatal("cap must reject over-reservation")
	}
	if err := g.MarkFirstByte("cheap", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := g.CommitNamed("cheap", "r1", 4, 1.5); err != nil {
		t.Fatal(err)
	}
	st, ok := g.NamedStatus("cheap")
	if !ok || st.SpentToday != 1.5 || st.Reserved != 0 {
		t.Fatalf("status = %+v ok=%v", st, ok)
	}
	if rem, limited := g.RemainingNamed("cheap"); !limited || rem != 8.5 {
		t.Fatalf("remaining = %v limited=%v", rem, limited)
	}
	// Pending with first_byte survives a crash and commits its estimate on reopen.
	if ok, err := g.ReserveNamed("cheap", "r3", 2); err != nil || !ok {
		t.Fatalf("reserve r3 ok=%v err=%v", ok, err)
	}
	if err := g.MarkFirstByte("cheap", "r3"); err != nil {
		t.Fatal(err)
	}
	g2, err := New(Options{StoragePath: path, Currency: "RUB", DayBoundary: "utc", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 10, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	st2, _ := g2.NamedStatus("cheap")
	if st2.SpentToday != 3.5 || st2.Reserved != 0 {
		t.Fatalf("reconciled status = %+v", st2)
	}
	if _, ok := g2.ledger.Pending["r3"]; ok {
		t.Fatal("reconciled pending entry was not removed")
	}
	// Corrupt pending file is not fatal? New returns error on corrupt JSON by design.
	if _, err := New(Options{StoragePath: filepath.Join(t.TempDir(), "none.json"), Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 1, DayBoundary: "utc", HardStop: true},
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestNamedBudgetLocalBoundaryAndFailureRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{StoragePath: path, Currency: "RUB", DayBoundary: "local", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 0, MonthlyLimit: 0, DayBoundary: "local", HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := g.ReserveNamed("cheap", "x", 1)
	if err != nil || !ok {
		t.Fatalf("reserve ok=%v err=%v", ok, err)
	}
	if err := g.CommitNamed("cheap", "x", 1, 0); err != nil {
		t.Fatal(err)
	}
	st, _ := g.NamedStatus("cheap")
	if st.SpentToday != 0 || st.Reserved != 0 {
		t.Fatalf("released status = %+v", st)
	}
	if _, err := g.ReserveNamed("missing", "y", 1); err == nil {
		t.Fatal("unknown budget must error")
	}
	g.now = func() time.Time { return time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC) }
	if ok, _ := g.ReserveNamed("cheap", "z", 5); !ok {
		t.Fatal("unlimited hard-stop budget must reserve")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ledger missing: %v", err)
	}
}

func TestReloadNamedBudgetsHardStopAndStatuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{StoragePath: path, Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 10, MonthlyLimit: 100, HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	g.SetDayBoundary("utc")
	if g.dayBoundary != "utc" {
		t.Fatalf("day boundary = %q", g.dayBoundary)
	}
	g.SetBudgets(map[string]BudgetConfig{
		"cheap": {DailyLimit: 5, MonthlyLimit: 50, DayBoundary: "utc", HardStop: true},
		"track": {DailyLimit: 1, MonthlyLimit: 1, DayBoundary: "utc", HardStop: false},
	})
	if ok, err := g.ReserveNamed("cheap", "r1", 4); err != nil || !ok {
		t.Fatalf("reserve r1 ok=%v err=%v", ok, err)
	}
	if ok, _ := g.ReserveNamed("cheap", "r2", 2); ok {
		t.Fatal("hard-stop budget must reject over-reservation after reload")
	}
	if ok, err := g.ReserveNamed("track", "t1", 100); err != nil || !ok {
		t.Fatalf("non-hard-stop budget must not reject: ok=%v err=%v", ok, err)
	}
	if err := g.CommitNamed("track", "t1", 100, 3); err != nil {
		t.Fatal(err)
	}
	if err := g.CommitNamed("cheap", "r1", 4, 4); err != nil {
		t.Fatal(err)
	}
	if err := g.CommitNamed("missing", "x", 0, 0); err == nil {
		t.Fatal("unknown budget commit must error")
	}
	if err := g.MarkFirstByte("missing", "x"); err != nil {
		t.Fatalf("unknown budget MarkFirstByte must be a no-op: %v", err)
	}
	if _, limited := g.RemainingNamed("maybe"); limited {
		t.Fatal("unknown budget must not report remaining")
	}
	all := g.NamedStatuses()
	if len(all) != 2 {
		t.Fatalf("statuses = %+v", all)
	}
	if all["cheap"].SpentToday != 4 || all["cheap"].Reserved != 0 || all["cheap"].DailyLimit != 5 {
		t.Fatalf("cheap status = %+v", all["cheap"])
	}
	if all["track"].SpentToday != 3 || all["track"].Reserved != 0 {
		t.Fatalf("track status = %+v", all["track"])
	}
	if rem, limited := g.RemainingNamed("cheap"); !limited || rem != 1 {
		t.Fatalf("remaining cheap = %v limited=%v", rem, limited)
	}
	if rem, limited := g.RemainingNamed("track"); !limited || rem != 0 {
		t.Fatalf("remaining track = %v limited=%v", rem, limited)
	}
	// Mutating the status snapshot must not affect Guard state.
	all["cheap"] = Status{}
	if st, _ := g.NamedStatus("cheap"); st.SpentToday != 4 {
		t.Fatalf("status snapshot aliased guard state: %+v", st)
	}
}
