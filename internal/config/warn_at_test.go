package config

import "testing"

func TestBudgetWarnAtValidationAndDefaults(t *testing.T) {
	t.Setenv("WARN_KEY", "dummy")
	base := `
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 10, monthly: 100}
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${WARN_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: p, model: m}]
`
	cfg, err := Parse([]byte(base))
	if err != nil {
		t.Fatalf("default warn_at: %v", err)
	}
	if got := cfg.BudgetGuard.WarnRatio(); got != DefaultBudgetWarnAt {
		t.Fatalf("default WarnRatio = %v", got)
	}
	withWarn := func(v string) []byte {
		return []byte(`version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 10, monthly: 100}
  warn_at: ` + v + `
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${WARN_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: p, model: m}]
`)
	}
	cfg, err = Parse(withWarn("0.5"))
	if err != nil || cfg.BudgetGuard.WarnRatio() != 0.5 {
		t.Fatalf("warn_at 0.5: cfg=%v err=%v", cfg, err)
	}
	cfg, err = Parse(withWarn("0"))
	if err != nil || cfg.BudgetGuard.WarnRatio() != 0 {
		t.Fatalf("warn_at 0: err=%v", err)
	}
	if _, err := Parse(withWarn("1.5")); err == nil {
		t.Fatal("warn_at > 1 must fail")
	}
	if _, err := Parse(withWarn("-0.1")); err == nil {
		t.Fatal("negative warn_at must fail")
	}
}
