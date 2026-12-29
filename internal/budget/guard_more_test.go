package budget

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewErrors(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("empty storage path must fail")
	}
	corrupt := filepath.Join(t.TempDir(), "usage.json")
	if err := os.WriteFile(corrupt, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{StoragePath: corrupt, Currency: "RUB"}); err == nil {
		t.Fatal("corrupt ledger must fail")
	}
	foreign := filepath.Join(t.TempDir(), "usage.json")
	if err := os.WriteFile(foreign, []byte(`{"currency":"USD","spent_daily":{},"spent_monthly":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{StoragePath: foreign, Currency: "RUB"}); err == nil {
		t.Fatal("currency mismatch must fail")
	}
	if _, err := New(Options{StoragePath: t.TempDir(), Currency: "RUB"}); err == nil {
		t.Fatal("unreadable ledger path must fail")
	}
	empty := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{StoragePath: empty, Currency: "RUB"}); err != nil {
		t.Fatalf("empty ledger must load: %v", err)
	}
}

func TestMonthlyLimitAndUnlimited(t *testing.T) {
	g := newTestGuard(t, 0, 2.0)
	if !g.Reserve(1.0) {
		t.Fatal("first reserve failed")
	}
	if g.Reserve(1.5) {
		t.Fatal("monthly over-limit reserve must fail")
	}
	if err := g.Commit(1.0, 1.0); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if g.Reserve(1.2) {
		t.Fatal("second monthly over-limit reserve must fail")
	}
	if !g.Reserve(0.9) {
		t.Fatal("reserve within remaining monthly limit failed")
	}
	if st := g.Status(); st.SpentMonth != 1.0 || st.MonthlyLimit != 2.0 || st.Currency != "RUB" {
		t.Fatalf("status = %+v", st)
	}

	unlimited := newTestGuard(t, 0, 0)
	if !unlimited.Reserve(1e9) {
		t.Fatal("zero limits must be unlimited")
	}
}

func TestCommitClampsNegativeInputsAndReportsPersistErrors(t *testing.T) {
	g := newTestGuard(t, 1.0, 10.0)
	if err := g.Commit(-1, -5); err != nil {
		t.Fatalf("negative commit: %v", err)
	}
	if st := g.Status(); st.SpentToday != 0 || st.Reserved != 0 {
		t.Fatalf("negative commit changed state: %+v", st)
	}
	if !g.Reserve(0.1) {
		t.Fatal("reserve failed")
	}
	if err := g.Commit(0.1, 0.2); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken, err := New(Options{StoragePath: filepath.Join(t.TempDir(), "usage.json"), Currency: "RUB", DailyLimit: 10})
	if err != nil {
		t.Fatalf("New before persist error: %v", err)
	}
	broken.path = filepath.Join(blocker, "usage.json")
	if !broken.Reserve(1) {
		t.Fatal("reserve failed")
	}
	if err := broken.Commit(1, 1); err == nil {
		t.Fatal("expected ledger persist error")
	}
}
