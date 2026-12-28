package config

import (
	"strings"
	"testing"
)

func sampleYAML() string {
	return `
version: "1"
budget_guard:
  currency: RUB
  limits:
    daily: 100
    monthly: 1000
providers:
  aitunnel:
    base_url: "https://aitunnel.example/v1/"
    api_key: "${TEST_AITUNNEL_KEY}"
    models:
      free-a:
        upstream_name: "qwen-a"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
      free-b:
        upstream_name: "qwen-b"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
  redmadrouter:
    base_url: "https://redmad.example/v1"
    api_key: "${TEST_REDMAD_KEY}"
    currency: RUB
    models:
      premium:
        upstream_name: "deepseek-v4"
        cost_per_1m_input: 10
        cost_per_1m_output: 40
aliases:
  librewrap/free:
    type: pool
    pool:
      - provider: aitunnel
        model: free-a
        priority: 1
      - provider: aitunnel
        model: free-b
        priority: 2
    sticky:
      enabled: true
  librewrap/premium:
    type: direct
    provider: redmadrouter
    model: premium
    budget_guard_enforced: true
`
}

func TestParseValid(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "test-a")
	t.Setenv("TEST_REDMAD_KEY", "test-r")
	cfg, err := Parse([]byte(sampleYAML()))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Providers["aitunnel"].BaseURL != "https://aitunnel.example/v1" {
		t.Fatalf("base_url not normalized: %q", cfg.Providers["aitunnel"].BaseURL)
	}
	if cfg.Providers["aitunnel"].APIKey != "test-a" {
		t.Fatalf("env not expanded")
	}
	free := cfg.Aliases["librewrap/free"]
	if free.Strategy != "round_robin" {
		t.Fatalf("default strategy = %q", free.Strategy)
	}
	if free.Sticky.Header != "X-Session-ID" || free.Sticky.TTLSec != 3600 {
		t.Fatalf("sticky defaults: %+v", free.Sticky)
	}
	if len(free.FallbackPolicy.RetryOnStatus) == 0 {
		t.Fatalf("retry statuses default missing")
	}
	if cfg.Providers["aitunnel"].TimeoutSec != 60 {
		t.Fatalf("timeout default: %d", cfg.Providers["aitunnel"].TimeoutSec)
	}
	if !cfg.PoolHealth.IsEnabled() || cfg.PoolHealth.BaseCooldownSec != 30 || cfg.PoolHealth.MaxCooldownSec != 300 {
		t.Fatalf("pool_health defaults: %+v", cfg.PoolHealth)
	}
}

func TestPoolHealthConfig(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := strings.Replace(sampleYAML(), "version: \"1\"", "version: \"1\"\npool_health:\n  enabled: false\n  base_cooldown_sec: 5\n  max_cooldown_sec: 10", 1)
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.PoolHealth.IsEnabled() || cfg.PoolHealth.BaseCooldownSec != 5 || cfg.PoolHealth.MaxCooldownSec != 10 {
		t.Fatalf("pool_health = %+v", cfg.PoolHealth)
	}
}

func TestParseMissingEnv(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "test-a")
	t.Setenv("TEST_REDMAD_KEY", "")
	_, err := Parse([]byte(sampleYAML()))
	if err == nil || !strings.Contains(err.Error(), "TEST_REDMAD_KEY") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}

func TestParseLiteralAPIKeyRejected(t *testing.T) {
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := strings.Replace(sampleYAML(), "${TEST_AITUNNEL_KEY}", "sk-hardcoded", 1)
	_, err := Parse([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "environment reference") {
		t.Fatalf("expected env reference error, got %v", err)
	}
}

func TestParsePoolRejectsPaidModel(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := strings.Replace(sampleYAML(), "      - provider: aitunnel\n        model: free-b", "      - provider: redmadrouter\n        model: premium", 1)
	_, err := Parse([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "pool entry") || !strings.Contains(err.Error(), "is paid") {
		t.Fatalf("expected paid pool error, got %v", err)
	}
}

func TestParsePaidDirectRequiresBudgetGuard(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := strings.Replace(sampleYAML(), "budget_guard_enforced: true", "budget_guard_enforced: false", 1)
	_, err := Parse([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "budget_guard_enforced") {
		t.Fatalf("expected budget guard requirement, got %v", err)
	}
}

func TestParseUnknownFieldRejected(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := sampleYAML() + "\nunknown_top_level: 1\n"
	_, err := Parse([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "unknown_top_level") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
}

func TestParseUnknownAliasReference(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	raw := strings.Replace(sampleYAML(), "provider: redmadrouter", "provider: missing", 1)
	_, err := Parse([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("expected unknown provider error, got %v", err)
	}
}
