package budget

import (
	"path/filepath"
	"testing"
)

func TestReconcileRebuildsReservedFromPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{
		StoragePath: path, Currency: "RUB",
		Budgets: map[string]BudgetConfig{
			"cheap": {DailyLimit: 100, MonthlyLimit: 1000, DayBoundary: "utc", HardStop: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := g.ReserveNamed("cheap", "r1", 4); err != nil || !ok {
		t.Fatalf("reserve: ok=%v err=%v", ok, err)
	}
	if drift, err := g.Reconcile(); err != nil || drift != 0 {
		t.Fatalf("clean reconcile: drift=%d err=%v", drift, err)
	}
	g.reservedBy["cheap"] = 999
	g.reservedBy["ghost"] = 7
	drift, err := g.Reconcile()
	if err != nil || drift != 2 {
		t.Fatalf("drifted reconcile: drift=%d err=%v", drift, err)
	}
	if g.reservedBy["cheap"] != toUnits(4) {
		t.Fatalf("cheap reserved = %d, want %d", g.reservedBy["cheap"], toUnits(4))
	}
	if g.reservedBy["ghost"] != 0 {
		t.Fatalf("ghost reserved = %d, want 0", g.reservedBy["ghost"])
	}
	if _, ok := g.ledger.Pending["r1"]; !ok {
		t.Fatal("reconcile released an active pending reservation")
	}
	if drift, err := g.Reconcile(); err != nil || drift != 0 {
		t.Fatalf("second reconcile: drift=%d err=%v", drift, err)
	}
}
