package budget

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzNewWithLedgerBytes(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"version":2,"currency":"RUB","pending":{"r1":{"budget":"cheap","amount":1,"first_byte":true}}}`,
		`{"version":1,"currency":"USD"}`,
		`{broken`,
		``,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "usage.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return
		}
		g, err := New(Options{
			StoragePath: path,
			Currency:    "RUB",
			Budgets: map[string]BudgetConfig{
				"cheap": {DailyLimit: 10, MonthlyLimit: 100, HardStop: true},
			},
		})
		if err != nil || g == nil {
			return
		}
		_ = g.Status()
		_ = g.NamedStatuses()
	})
}
