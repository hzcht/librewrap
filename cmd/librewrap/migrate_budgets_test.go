package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func migrateTestYAML(withBudgets bool) string {
	budgets := ""
	if withBudgets {
		budgets = `  budgets:
    cheap:
      daily_limit: 30.0
      monthly_limit: 600.0
      hard_stop: true
      day_boundary: local

`
	}
	return `version: "1"
budget_guard:
  currency: RUB
  day_boundary: local
  limits:
    daily: 150.0
    monthly: 2000.0
` + budgets + `providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${MIG_KEY}"
    models:
      paid:
        upstream_name: "paid"
        cost_per_1m_input: 1
        cost_per_1m_output: 2
aliases:
  # legacy alias comment
  librewrap/legacy:
    type: direct
    provider: p
    model: paid
    budget_guard_enforced: true # keep inline comment
    fallback_policy:
      enabled: false
`
}

func TestMigrateBudgetsCreatesNamedBudgetsAndBackup(t *testing.T) {
	t.Setenv("MIG_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	original := migrateTestYAML(true)
	if err := os.WriteFile(cfgPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"migrate-budgets", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("migrate-budgets: %v", err)
	}
	if !strings.Contains(out.String(), "migrated alias librewrap/legacy -> budget legacy_librewrap_legacy") {
		t.Fatalf("output = %q", out.String())
	}
	backups, err := filepath.Glob(cfgPath + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v err=%v", backups, err)
	}
	backupData, err := os.ReadFile(backups[0])
	if err != nil || string(backupData) != original {
		t.Fatalf("backup mismatch err=%v", err)
	}
	merged, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(merged)
	for _, want := range []string{
		"# legacy alias comment",
		"# keep inline comment",
		`budget: "legacy_librewrap_legacy"`,
		"    legacy_librewrap_legacy:",
		"      daily_limit: 150",
		"      monthly_limit: 2000",
		"      hard_stop: true",
		`      day_boundary: "local"`,
		"    cheap:",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("migrated config missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "dummy-secret") {
		t.Fatalf("migrated config leaked secret")
	}
	cfg, err := config.Parse(merged)
	if err != nil {
		t.Fatalf("migrated config invalid: %v\n%s", err, text)
	}
	if cfg.Aliases["librewrap/legacy"].Budget != "legacy_librewrap_legacy" {
		t.Fatalf("alias budget = %q", cfg.Aliases["librewrap/legacy"].Budget)
	}
	if b := cfg.BudgetGuard.Budgets["legacy_librewrap_legacy"]; b == nil || b.DailyLimit != 150 || b.MonthlyLimit != 2000 || !b.HardStopEnabled() || b.DayBoundary != "local" {
		t.Fatalf("new budget = %+v", b)
	}
	if legacy := legacyBudgetAliases(cfg); len(legacy) != 0 {
		t.Fatalf("legacy aliases remain: %v", legacy)
	}

	out.Reset()
	if err := runWithOutput([]string{"migrate-budgets", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("second migrate-budgets: %v", err)
	}
	if !strings.Contains(out.String(), "no legacy budgets to migrate") {
		t.Fatalf("second output = %q", out.String())
	}
	backups2, _ := filepath.Glob(cfgPath + ".bak-*")
	if len(backups2) != 1 {
		t.Fatalf("second run created backup: %v", backups2)
	}
}

func TestMigrateBudgetsDryRunAndMissingBudgetsBlock(t *testing.T) {
	t.Setenv("MIG_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	original := migrateTestYAML(false)
	if err := os.WriteFile(cfgPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"migrate-budgets", "--dry-run", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !strings.Contains(out.String(), "would bind alias librewrap/legacy -> budget legacy_librewrap_legacy") {
		t.Fatalf("dry-run output = %q", out.String())
	}
	if data, _ := os.ReadFile(cfgPath); string(data) != original {
		t.Fatal("dry-run modified config")
	}
	if backups, _ := filepath.Glob(cfgPath + ".bak-*"); len(backups) != 0 {
		t.Fatalf("dry-run created backup: %v", backups)
	}
	out.Reset()
	if err := runWithOutput([]string{"migrate-budgets", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("migrate without budgets block: %v", err)
	}
	merged, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(merged)
	if err != nil {
		t.Fatalf("migrated config invalid: %v\n%s", err, merged)
	}
	if cfg.Aliases["librewrap/legacy"].Budget == "" {
		t.Fatalf("alias was not bound:\n%s", merged)
	}
	if cfg.BudgetGuard.Budgets[cfg.Aliases["librewrap/legacy"].Budget] == nil {
		t.Fatalf("budget missing:\n%s", merged)
	}
	out.Reset()
	if err := runWithOutput([]string{"migrate-budgets", "--config", cfgPath}, &out, &errBuf); err != nil || !strings.Contains(out.String(), "no legacy budgets") {
		t.Fatalf("second run err=%v out=%q", err, out.String())
	}
}

func TestUniqueLegacyBudgetName(t *testing.T) {
	used := map[string]bool{"legacy_librewrap_x": true}
	if got := uniqueLegacyBudgetName("librewrap/x", used); got != "legacy_librewrap_x_2" {
		t.Fatalf("collision name = %q", got)
	}
	if got := uniqueLegacyBudgetName("librewrap/a-b.c", map[string]bool{}); got != "legacy_librewrap_a_b_c" {
		t.Fatalf("sanitized name = %q", got)
	}
}
