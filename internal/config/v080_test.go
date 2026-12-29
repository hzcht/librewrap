package config

import (
	"fmt"
	"strings"
	"testing"
)

const v080DefaultBudgets = `budgets:
    cheap:
      daily_limit: 10
      monthly_limit: 100
      hard_stop: true`

func v080YAML(modelExtra, budgets, aliases string) string {
	return fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
  %s
providers:
  free:
    base_url: "https://free.example/v1"
    api_key: "${TEST_FREE_KEY}"
    models:
      m:
        upstream_name: m
%s
  paid:
    base_url: "https://paid.example/v1"
    api_key: "${TEST_PAID_KEY}"
    currency: RUB
    models:
      flash:
        upstream_name: flash
        cost_per_1m_input: 10
        cost_per_1m_output: 20
        max_output_tokens: 1000
aliases:
  free-pool:
    type: pool
    pool:
      - {provider: free, model: m, priority: 1}
  cheap-pool:
    type: pool
    budget: cheap
    pool:
      - {provider: paid, model: flash, priority: 1}
  premium:
    type: direct
    provider: paid
    model: flash
    budget_guard_enforced: true
    explicit_only: true
%s
`, budgets, modelExtra, aliases)
}

func parseV080(t *testing.T, yml string) (*Config, error) {
	t.Helper()
	t.Setenv("TEST_FREE_KEY", "free-key")
	t.Setenv("TEST_PAID_KEY", "paid-key")
	return Parse([]byte(yml))
}

func TestV080ConfigDefaultsAndNamedBudget(t *testing.T) {
	budgets := `budgets:
    cheap:
      daily_limit: 10
      monthly_limit: 100
    premium:
      daily_limit: 50
      monthly_limit: 500
      hard_stop: false
      day_boundary: "utc"`
	model := `        supports_stream_options: false
        stream_idle_timeout_sec: 30
        param_dialect:
          max_tokens: max_completion_tokens`
	aliases := `  auto:
    type: ladder
    tiers: ["free-pool", "cheap-pool"]
    restick_after_escalation: true
    sticky:
      enabled: true
      header: "X-Session-ID"
      fallback_to_client_hash: true`
	cfg, err := parseV080(t, v080YAML(model, budgets, aliases))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.BudgetGuard.DayBoundary != "local" {
		t.Fatalf("default day_boundary = %q", cfg.BudgetGuard.DayBoundary)
	}
	bc := cfg.BudgetGuard.BudgetConfigs()
	if bc["cheap"].DayBoundary != "local" || !bc["cheap"].HardStop {
		t.Fatalf("cheap budget defaults = %+v", bc["cheap"])
	}
	if bc["premium"].DayBoundary != "utc" || bc["premium"].HardStop {
		t.Fatalf("premium budget = %+v", bc["premium"])
	}
	auto := cfg.Aliases["auto"]
	if auto == nil || len(auto.EscalateOn) != 4 {
		t.Fatalf("ladder defaults: %+v", auto)
	}
	if !auto.RestickAfterEscalation {
		t.Fatal("restick_after_escalation lost")
	}
	m := cfg.Providers["free"].Models["m"]
	if m.StreamOptionsSupported() {
		t.Fatal("supports_stream_options: false not honored")
	}
	if m.StreamIdleTimeoutSec != 30 {
		t.Fatalf("stream_idle_timeout_sec = %d", m.StreamIdleTimeoutSec)
	}
	if m.ParamDialect["max_tokens"] != "max_completion_tokens" {
		t.Fatalf("param_dialect = %+v", m.ParamDialect)
	}
	if cfg.Aliases["cheap-pool"].Budget != "cheap" {
		t.Fatal("named budget binding lost")
	}
}

func TestV080ConfigRejectsInvalidBudgets(t *testing.T) {
	tests := []struct {
		name, budgets, aliases, want string
	}{
		{
			name:    "invalid global day boundary",
			budgets: "day_boundary: \"marshal\"\n  " + v080DefaultBudgets,
			want:    "budget_guard.day_boundary",
		},
		{
			name:    "invalid budget day boundary",
			budgets: "budgets:\n    cheap:\n      daily_limit: 10\n      day_boundary: \"marshal\"",
			want:    "day_boundary must be",
		},
		{
			name:    "negative daily limit",
			budgets: "budgets:\n    cheap:\n      daily_limit: -1\n      monthly_limit: 100",
			want:    "limits must be non-negative",
		},
		{
			name:    "negative monthly limit",
			budgets: "budgets:\n    cheap:\n      daily_limit: 10\n      monthly_limit: -5",
			want:    "limits must be non-negative",
		},
		{
			name:    "unknown budget reference",
			budgets: v080DefaultBudgets,
			aliases: "  bad:\n    type: pool\n    budget: missing\n    pool:\n      - {provider: free, model: m, priority: 1}",
			want:    "unknown budget_guard.budgets",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseV080(t, v080YAML("", tc.budgets, tc.aliases))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestV080ConfigRejectsInvalidModelsAndLadders(t *testing.T) {
	ladder := func(extra string) string {
		return "  auto:\n    type: ladder\n    tiers: [\"free-pool\", \"cheap-pool\"]\n" + extra
	}
	tests := []struct {
		name, modelExtra, budgets, aliases, want string
	}{
		{
			name:       "param dialect unsupported target",
			modelExtra: "        param_dialect:\n          max_tokens: max_new_tokens",
			budgets:    v080DefaultBudgets,
			want:       "param_dialect only supports",
		},
		{
			name:       "param dialect unsupported source",
			modelExtra: "        param_dialect:\n          temperature: top_p",
			budgets:    v080DefaultBudgets,
			want:       "param_dialect only supports",
		},
		{
			name:       "negative model stream idle timeout",
			modelExtra: "        stream_idle_timeout_sec: -1",
			budgets:    v080DefaultBudgets,
			want:       "stream_idle_timeout_sec must be non-negative",
		},
		{
			name:    "ladder one tier",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"free-pool\"]",
			want:    "at least two tiers",
		},
		{
			name:    "ladder duplicate tier",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"free-pool\", \"free-pool\"]",
			want:    "duplicate tier",
		},
		{
			name:    "ladder unknown tier",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"free-pool\", \"missing\"]",
			want:    "references unknown alias",
		},
		{
			name:    "ladder explicit only tier",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"cheap-pool\", \"premium\"]",
			want:    "explicit_only",
		},
		{
			name:    "ladder tier is ladder",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"free-pool\", \"inner\"]\n  inner:\n    type: ladder\n    tiers: [\"free-pool\", \"cheap-pool\"]",
			want:    "must be a pool or direct alias",
		},
		{
			name:    "ladder defines pool",
			budgets: v080DefaultBudgets,
			aliases: "  auto:\n    type: ladder\n    tiers: [\"free-pool\", \"cheap-pool\"]\n    pool:\n      - {provider: free, model: m, priority: 1}",
			want:    "must not define provider/model/pool",
		},
		{
			name:    "ladder last tier budget must hard stop",
			budgets: "budgets:\n    cheap:\n      daily_limit: 10\n      monthly_limit: 100\n      hard_stop: false",
			aliases: ladder(""),
			want:    "hard_stop: true",
		},
		{
			name:    "ladder escalation client error",
			budgets: v080DefaultBudgets,
			aliases: ladder("    escalate_on: [\"client_error\"]"),
			want:    "unsupported reason",
		},
		{
			name:    "ladder escalation budget exhausted",
			budgets: v080DefaultBudgets,
			aliases: ladder("    escalate_on: [\"budget_exhausted\"]"),
			want:    "unsupported reason",
		},
		{
			name:    "ladder negative min reserve",
			budgets: v080DefaultBudgets,
			aliases: ladder("    escalation_min_reserve_sec: -1"),
			want:    "must be non-negative",
		},
		{
			name:    "paid pool without budget",
			budgets: v080DefaultBudgets,
			aliases: "  paid-nobudget:\n    type: pool\n    pool:\n      - {provider: paid, model: flash, priority: 1}",
			want:    "zero-cost pools are required",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseV080(t, v080YAML(tc.modelExtra, tc.budgets, tc.aliases))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}
