package config

import (
	"strings"
	"testing"
)

func parseOnCapConfig(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	t.Setenv("ONCAP_KEY", "dummy")
	return Parse([]byte(yaml))
}

const onCapBase = `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    premium:
      daily_limit: 10
      monthly_limit: 100
      hard_stop: ON_CAP_HARD_STOP
      on_cap: ON_CAP_VALUE
#EXTRA#
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${ONCAP_KEY}"
    models:
      exp:
        upstream_name: "exp"
        cost_per_1m_input: 10
        cost_per_1m_output: 10
      cheap:
        upstream_name: "cheap"
aliases:
  premium:
    type: direct
    provider: p
    model: exp
    budget: premium
    budget_guard_enforced: true
    explicit_only: true
  cheap:
    type: pool
    pool: [{provider: p, model: cheap}]
  target:
    type: pool
    pool: [{provider: p, model: cheap}]
`

func buildOnCapConfig(onCap, extra, hardStop string) string {
	s := strings.Replace(onCapBase, "ON_CAP_VALUE", onCap, 1)
	s = strings.Replace(s, "ON_CAP_HARD_STOP", hardStop, 1)
	return strings.Replace(s, "#EXTRA#", extra, 1)
}

func TestNamedBudgetOnCapValidation(t *testing.T) {
	cfg, err := parseOnCapConfig(t, buildOnCapConfig("block", "", "true"))
	if err != nil {
		t.Fatalf("block config: %v", err)
	}
	if got := cfg.BudgetGuard.Budgets["premium"].OnCapMode(); got != BudgetOnCapBlock {
		t.Fatalf("on_cap = %q", got)
	}

	cfg, err = parseOnCapConfig(t, buildOnCapConfig("downgrade", "      downgrade_to: cheap", "true"))
	if err != nil {
		t.Fatalf("valid downgrade config: %v", err)
	}
	if got := cfg.BudgetGuard.Budgets["premium"].OnCapMode(); got != BudgetOnCapDowngrade {
		t.Fatalf("on_cap = %q", got)
	}

	cases := []struct {
		name     string
		onCap    string
		extra    string
		hardStop string
		want     string
	}{
		{"invalid mode", "sometimes", "", "true", "on_cap must be"},
		{"missing target", "downgrade", "", "true", "requires downgrade_to"},
		{"unknown target", "downgrade", "      downgrade_to: missing", "true", "references unknown alias"},
		{"same alias", "downgrade", "      downgrade_to: premium", "true", "must not point to the same alias"},
		{"downgrade_to without mode", "block", "      downgrade_to: cheap", "true", "downgrade_to is only valid"},
		{"downgrade without hard stop", "downgrade", "      downgrade_to: cheap", "false", "requires hard_stop: true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseOnCapConfig(t, buildOnCapConfig(tc.onCap, tc.extra, tc.hardStop))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestNamedBudgetDowngradeTargetRejectsExplicitAndUpwardAndCycles(t *testing.T) {
	t.Setenv("ONCAP_KEY", "dummy")
	explicitTarget := `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    a:
      daily_limit: 10
      hard_stop: true
      on_cap: downgrade
      downgrade_to: b
    b:
      daily_limit: 10
      hard_stop: true
      on_cap: downgrade
      downgrade_to: a
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${ONCAP_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a:
    type: pool
    budget: a
    pool: [{provider: p, model: m}]
  b:
    type: pool
    budget: b
    pool: [{provider: p, model: m}]
`
	if _, err := parseOnCapConfig(t, explicitTarget); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle err = %v", err)
	}

	upward := `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    src:
      daily_limit: 10
      hard_stop: true
      on_cap: downgrade
      downgrade_to: expensive
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${ONCAP_KEY}"
    models:
      free: {upstream_name: free}
      paid: {upstream_name: paid, cost_per_1m_input: 10, cost_per_1m_output: 10}
aliases:
  src:
    type: pool
    budget: src
    pool: [{provider: p, model: free}]
  expensive:
    type: direct
    provider: p
    model: paid
    budget_guard_enforced: true
`
	if _, err := parseOnCapConfig(t, upward); err == nil || !strings.Contains(err.Error(), "must not be more expensive") {
		t.Fatalf("upward target err = %v", err)
	}

	explicitOnlyTarget := `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    premium:
      daily_limit: 10
      hard_stop: true
      on_cap: downgrade
      downgrade_to: target
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${ONCAP_KEY}"
    models:
      exp: {upstream_name: exp, cost_per_1m_input: 10, cost_per_1m_output: 10}
      cheap: {upstream_name: cheap}
aliases:
  premium:
    type: direct
    provider: p
    model: exp
    budget: premium
    explicit_only: true
  target:
    type: pool
    explicit_only: true
    pool: [{provider: p, model: cheap}]
`
	if _, err := parseOnCapConfig(t, explicitOnlyTarget); err == nil || !strings.Contains(err.Error(), "must not be explicit_only") {
		t.Fatalf("explicit target err = %v", err)
	}
}
