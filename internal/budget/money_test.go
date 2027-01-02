package budget

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLedgerV2MigratesToIntegerUnits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	payload := `{
  "version": 2,
  "currency": "RUB",
  "spent_daily": {"2026-12-30": 0.069},
  "spent_monthly": {"2026-12": 1.2345},
  "budgets": {"cheap": {
    "day": {"key": "2026-12-30", "spent": 1.5},
    "month": {"key": "2026-12", "spent": 3.25},
    "reserved": 0.5
  }},
  "pending": {"r1": {"budget": "cheap", "amount": 2, "first_byte": true}}
}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	g, err := New(Options{
		StoragePath: path, Currency: "RUB", DayBoundary: "utc",
		Budgets: map[string]BudgetConfig{
			"cheap": {DailyLimit: 10, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if g.ledger.Version != ledgerVersion {
		t.Fatalf("version = %d, want %d", g.ledger.Version, ledgerVersion)
	}
	if got := g.ledger.SpentDaily["2026-12-30"]; got != toUnits(0.069) {
		t.Fatalf("migrated daily units = %d, want %d", got, toUnits(0.069))
	}
	if got := g.ledger.SpentMonthly["2026-12"]; got != toUnits(1.2345) {
		t.Fatalf("migrated monthly units = %d, want %d", got, toUnits(1.2345))
	}
	if len(g.ledger.Pending) != 0 {
		t.Fatalf("pending entries were not reconciled: %+v", g.ledger.Pending)
	}
	nl := g.ledger.Budgets["cheap"]
	if nl == nil {
		t.Fatal("migrated named budget missing")
	}
	if nl.Day.Key != now.Format(dayLayout) || nl.Day.Spent != toUnits(2) {
		t.Fatalf("reconciled day ledger = %+v (want key %s)", nl.Day, now.Format(dayLayout))
	}
	if nl.Month.Key != now.Format(monthLayout) || nl.Month.Spent != toUnits(2) {
		t.Fatalf("reconciled month ledger = %+v (want key %s)", nl.Month, now.Format(monthLayout))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"version":3`, `"spent_daily_units"`, `"spent_units"`, `"amount_units"`} {
		if want == `"amount_units"` {
			continue // no pending entries remain after reconciliation
		}
		if !strings.Contains(text, want) {
			t.Fatalf("migrated ledger missing %q: %s", want, text)
		}
	}
}

func TestIntegerUnitsAvoidMillionSmallCommitDrift(t *testing.T) {
	const n = 1_000_000
	var floatSum float64
	var unitSum int64
	for i := 0; i < n; i++ {
		floatSum += 0.0001
		unitSum += toUnits(0.0001)
	}
	if fromUnits(unitSum) != 100 {
		t.Fatalf("integer sum = %.10f, want 100", fromUnits(unitSum))
	}
	if floatSum == 100 {
		t.Fatal("expected float accumulation to show drift, but it was exact")
	}

	g, err := New(Options{StoragePath: filepath.Join(t.TempDir(), "usage.json"), Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	const key = "2026-12-30"
	for i := 0; i < n; i++ {
		g.ledger.SpentDaily[key] += toUnits(0.0001)
	}
	if got := fromUnits(g.ledger.SpentDaily[key]); got != 100 {
		t.Fatalf("ledger sum = %.10f, want 100", got)
	}
}
