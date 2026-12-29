package budget

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewInitializesMissingLedgerMapsAndReconciles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	payload := `{
  "version": 1,
  "currency": "RUB",
  "budgets": {"cheap": {"day": {"key": "old", "spent": 0}, "month": {"key": "old", "spent": 0}}},
  "pending": {
    "nil": null,
    "unknown": {"budget": "gone", "amount": 5, "first_byte": true},
    "zero": {"budget": "cheap", "amount": 0, "first_byte": true},
    "commit": {"budget": "cheap", "amount": 2, "first_byte": true},
    "release": {"budget": "cheap", "amount": 3, "first_byte": false}
  }
}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := New(Options{StoragePath: path, Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 10, MonthlyLimit: 100, HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if g.ledger.SpentDaily == nil || g.ledger.SpentMonthly == nil || g.ledger.Budgets == nil || g.ledger.Pending == nil {
		t.Fatalf("ledger maps not initialized: %+v", g.ledger)
	}
	if len(g.ledger.Pending) != 0 || len(g.reservedBy) != 0 {
		t.Fatalf("pending/reserved not reconciled: pending=%d reserved=%v", len(g.ledger.Pending), g.reservedBy)
	}
	st, ok := g.NamedStatus("cheap")
	if !ok || st.SpentToday != 2 || st.SpentMonth != 2 || st.Reserved != 0 {
		t.Fatalf("reconciled status = %+v ok=%v", st, ok)
	}
	if g.ledger.Version != 2 {
		t.Fatalf("ledger version = %d", g.ledger.Version)
	}
}

func TestReserveNamedEdgeBranchesAndPersistRollback(t *testing.T) {
	fixed := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{StoragePath: path, Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap":   {DailyLimit: 100, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
		"monthly": {MonthlyLimit: 5, DayBoundary: "utc", HardStop: true},
		"open":    {DayBoundary: "utc"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	g.now = func() time.Time { return fixed }
	g.ledger.Budgets = nil // budgetLedgerLocked must initialize a nil map.
	if ok, err := g.ReserveNamed("cheap", "", -5); err != nil || !ok {
		t.Fatalf("negative estimate with empty reqID: ok=%v err=%v", ok, err)
	}
	generated := fmt.Sprintf("r-%d", fixed.UnixNano())
	if _, exists := g.ledger.Pending[generated]; !exists {
		t.Fatalf("generated reqID %q missing from pending: %+v", generated, g.ledger.Pending)
	}
	if ok, err := g.ReserveNamed("cheap", "dup", 1); err != nil || !ok {
		t.Fatalf("first dup reserve: ok=%v err=%v", ok, err)
	}
	if ok, err := g.ReserveNamed("cheap", "dup", 1); err != nil || !ok {
		t.Fatalf("second dup reserve: ok=%v err=%v", ok, err)
	}
	if _, exists := g.ledger.Pending["dup-"+fmt.Sprintf("%d", fixed.UnixNano())]; !exists {
		t.Fatalf("duplicate reqID was not suffixed: %+v", g.ledger.Pending)
	}
	if ok, _ := g.ReserveNamed("monthly", "m1", 4); !ok {
		t.Fatal("reserve within monthly cap failed")
	}
	if ok, _ := g.ReserveNamed("monthly", "m2", 2); ok {
		t.Fatal("monthly hard-stop must reject over-reservation")
	}
	if rem, limited := g.RemainingNamed("open"); limited || rem != 0 {
		t.Fatalf("unlimited budget remaining = %v limited=%v", rem, limited)
	}

	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	brokenPath := filepath.Join(blocker, "usage.json")
	broken, err := New(Options{StoragePath: filepath.Join(t.TempDir(), "usage.json"), Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap": {DailyLimit: 10, HardStop: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	broken.path = brokenPath
	broken.now = func() time.Time { return fixed }
	if ok, err := broken.ReserveNamed("cheap", "r1", 2); ok || err == nil {
		t.Fatalf("broken persist must deny: ok=%v err=%v", ok, err)
	}
	if broken.reservedBy["cheap"] != 0 {
		t.Fatalf("reservation leaked after persist failure: %v", broken.reservedBy["cheap"])
	}
	if _, exists := broken.ledger.Pending["r1"]; exists {
		t.Fatal("pending entry leaked after persist failure")
	}

	keep := &pendingEntry{Budget: "cheap", Amount: 7, TS: "keep"}
	broken.ledger.Pending["r2"] = &pendingEntry{Budget: "cheap", Amount: 1, TS: "original"}
	broken.ledger.Pending["r2-"+fmt.Sprintf("%d", fixed.UnixNano())] = keep
	if ok, err := broken.ReserveNamed("cheap", "r2", 2); ok || err == nil {
		t.Fatalf("broken persist with existing pending must deny: ok=%v err=%v", ok, err)
	}
	got := broken.ledger.Pending["r2-"+fmt.Sprintf("%d", fixed.UnixNano())]
	if got == nil || got != keep || got.Amount != 7 || got.TS != "keep" {
		t.Fatalf("previous pending entry not restored: %+v", got)
	}
}

func TestCommitNamedNegativeInputsAndRemainingEdges(t *testing.T) {
	fixed := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "usage.json")
	g, err := New(Options{StoragePath: path, Currency: "RUB", Budgets: map[string]BudgetConfig{
		"cheap":   {DailyLimit: 10, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
		"monthly": {MonthlyLimit: 5, DayBoundary: "utc", HardStop: true},
		"open":    {DayBoundary: "utc"},
		"limited": {DailyLimit: 1, DayBoundary: "utc"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	g.now = func() time.Time { return fixed }
	if ok, err := g.ReserveNamed("cheap", "c1", 2); err != nil || !ok {
		t.Fatalf("reserve c1: ok=%v err=%v", ok, err)
	}
	if err := g.CommitNamed("cheap", "c1", -1, -1); err != nil {
		t.Fatalf("negative commit: %v", err)
	}
	if st, _ := g.NamedStatus("cheap"); st.SpentToday != 0 || st.Reserved != 0 {
		t.Fatalf("negative commit changed state: %+v", st)
	}
	g.ledger.Pending["z"] = &pendingEntry{Budget: "cheap", Amount: 0, TS: "zero"}
	g.reservedBy["cheap"] = 1
	if err := g.CommitNamed("cheap", "z", 1, 0); err != nil {
		t.Fatalf("zero-amount pending commit: %v", err)
	}
	if _, exists := g.ledger.Pending["z"]; exists {
		t.Fatal("zero-amount pending entry was not removed")
	}
	if ok, err := g.ReserveNamed("monthly", "m1", 2); err != nil || !ok {
		t.Fatalf("monthly reserve: ok=%v err=%v", ok, err)
	}
	if rem, limited := g.RemainingNamed("monthly"); !limited || rem != 3 {
		t.Fatalf("monthly remaining = %v limited=%v", rem, limited)
	}
	if err := g.CommitNamed("monthly", "m1", 2, 1); err != nil {
		t.Fatal(err)
	}
	if rem, limited := g.RemainingNamed("monthly"); !limited || rem != 4 {
		t.Fatalf("monthly remaining after commit = %v limited=%v", rem, limited)
	}
	if rem, limited := g.RemainingNamed("open"); limited || rem != 0 {
		t.Fatalf("unlimited remaining = %v limited=%v", rem, limited)
	}
	if ok, err := g.ReserveNamed("limited", "l1", 5); err != nil || !ok {
		t.Fatalf("non-hard-stop over-reserve: ok=%v err=%v", ok, err)
	}
	if rem, limited := g.RemainingNamed("limited"); !limited || rem != 0 {
		t.Fatalf("negative remaining must clamp to zero: rem=%v limited=%v", rem, limited)
	}
}

func TestPersistMarshalErrorAndReplaceFileAtomicErrors(t *testing.T) {
	g, err := New(Options{StoragePath: filepath.Join(t.TempDir(), "usage.json"), Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	g.ledger.SpentDaily["bad"] = math.NaN()
	if err := g.Commit(0, 1); err == nil || !strings.Contains(err.Error(), "encode ledger") {
		t.Fatalf("NaN ledger must fail encoding: %v", err)
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "ledger.json")
	if err := os.Mkdir(target+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceFileAtomic(target, []byte("x")); err == nil || !strings.Contains(err.Error(), "write temp ledger") {
		t.Fatalf("tmp directory must fail open: %v", err)
	}
	if err := os.Remove(target + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceFileAtomic(target, []byte("x")); err == nil || !strings.Contains(err.Error(), "replace ledger") {
		t.Fatalf("directory target must fail rename: %v", err)
	}
}
