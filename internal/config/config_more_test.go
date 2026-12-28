package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validConfig(t *testing.T) *Config {
	t.Helper()
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	cfg, err := Parse([]byte(sampleYAML()))
	if err != nil {
		t.Fatalf("Parse valid sample: %v", err)
	}
	return cfg
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestValidateMutations(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"version", func(c *Config) { c.Version = "2" }, "unsupported"},
		{"listen", func(c *Config) { c.Server.Listen = "nohost" }, "server.listen"},
		{"listen port", func(c *Config) { c.Server.Listen = "127.0.0.1:0" }, "port must be"},
		{"timeouts", func(c *Config) { c.Server.IdleTimeoutSec = 0 }, "timeouts must be positive"},
		{"log level", func(c *Config) { c.Logging.Level = "trace" }, "logging.level"},
		{"log format", func(c *Config) { c.Logging.Format = "xml" }, "logging.format"},
		{"currency empty", func(c *Config) { c.BudgetGuard.Currency = "" }, "currency must not be empty"},
		{"limits negative", func(c *Config) { c.BudgetGuard.Limits.Daily = -1 }, "limits must be non-negative"},
		{"limit status", func(c *Config) { c.BudgetGuard.OnLimitExceeded.HTTPStatus = 200 }, "http_status"},
		{"assumed tokens", func(c *Config) { c.BudgetGuard.AssumedMaxOutputTokens = 0 }, "assumed_max_output_tokens"},
		{"cooldown base", func(c *Config) { c.PoolHealth.BaseCooldownSec = 0 }, "base_cooldown_sec must be positive"},
		{"cooldown max below base", func(c *Config) { c.PoolHealth.MaxCooldownSec = 10 }, "max_cooldown_sec must be >="},
		{"providers empty", func(c *Config) { c.Providers = map[string]*Provider{} }, "providers must not be empty"},
		{"provider nil", func(c *Config) { c.Providers["nil"] = nil }, "empty definition"},
		{"provider url", func(c *Config) { c.Providers["aitunnel"].BaseURL = "ftp://x" }, "base_url"},
		{"provider currency", func(c *Config) { c.Providers["aitunnel"].Currency = "USD" }, "must match budget_guard.currency"},
		{"provider timeout", func(c *Config) { c.Providers["aitunnel"].TimeoutSec = 0 }, "timeout_sec"},
		{"models empty", func(c *Config) { c.Providers["aitunnel"].Models = map[string]*Model{} }, "models must not be empty"},
		{"model nil", func(c *Config) { c.Providers["aitunnel"].Models["nil"] = nil }, "empty definition"},
		{"upstream name", func(c *Config) { c.Providers["aitunnel"].Models["free-a"].UpstreamName = " " }, "upstream_name"},
		{"negative price", func(c *Config) { c.Providers["aitunnel"].Models["free-a"].CostPer1MInput = -1 }, "prices must be non-negative"},
		{"aliases empty", func(c *Config) { c.Aliases = map[string]*Alias{} }, "aliases must not be empty"},
		{"alias nil", func(c *Config) { c.Aliases["nil"] = nil }, "empty definition"},
		{"strategy", func(c *Config) { c.Aliases["librewrap/free"].Strategy = "random" }, "strategy must be"},
		{"type", func(c *Config) { c.Aliases["librewrap/free"].Type = "magic" }, "type must be"},
		{"sticky", func(c *Config) {
			a := c.Aliases["librewrap/free"]
			a.Sticky.Header = ""
			a.Sticky.TTLSec = 0
		}, "sticky requires header"},
		{"fallback first byte", func(c *Config) {
			c.Aliases["librewrap/free"].FallbackPolicy.FallbackUntilFirstByte = boolPtr(false)
		}, "fallback_until_first_byte_only cannot be false"},
		{"max retries", func(c *Config) {
			c.Aliases["librewrap/free"].FallbackPolicy.MaxRetries = intPtr(-1)
		}, "max_retries must be non-negative"},
		{"retry status", func(c *Config) {
			c.Aliases["librewrap/free"].FallbackPolicy.RetryOnStatus = []int{99}
		}, "invalid retry status"},
		{"pool provider file", func(c *Config) { c.Aliases["librewrap/free"].Provider = "aitunnel" }, "pool must use pool entries"},
		{"pool empty", func(c *Config) { c.Aliases["librewrap/free"].Pool = nil }, "pool must not be empty"},
		{"pool duplicate", func(c *Config) {
			a := c.Aliases["librewrap/free"]
			a.Pool = append(a.Pool, a.Pool[0])
		}, "duplicate pool entry"},
		{"pool unknown provider", func(c *Config) {
			c.Aliases["librewrap/free"].Pool[0].Provider = "missing"
		}, "unknown provider"},
		{"pool unknown model", func(c *Config) {
			c.Aliases["librewrap/free"].Pool[0].Model = "missing"
		}, "unknown model"},
		{"pool paid", func(c *Config) {
			c.Aliases["librewrap/free"].Pool[0] = PoolEntry{Provider: "redmadrouter", Model: "premium"}
		}, "is paid"},
		{"direct unknown provider", func(c *Config) { c.Aliases["librewrap/premium"].Provider = "missing" }, "unknown provider"},
		{"direct unknown model", func(c *Config) { c.Aliases["librewrap/premium"].Model = "missing" }, "unknown model"},
		{"direct fallback", func(c *Config) {
			c.Aliases["librewrap/premium"].FallbackPolicy.Enabled = boolPtr(true)
		}, "direct alias cannot enable fallback"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			tc.mutate(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestAliasNamesAndToggles(t *testing.T) {
	cfg := validConfig(t)
	names := cfg.AliasNames()
	if len(names) != 2 || names[0] != "librewrap/free" || names[1] != "librewrap/premium" {
		t.Fatalf("AliasNames() = %v", names)
	}
	if !(UsageFallbackConfig{}).EstimateEnabled() || !(UsageFallbackConfig{}).InjectStreamUsage() {
		t.Fatal("usage fallback defaults must be enabled")
	}
	off := UsageFallbackConfig{Enabled: boolPtr(false), IncludeUsageInStream: boolPtr(false)}
	if off.EstimateEnabled() || off.InjectStreamUsage() {
		t.Fatal("explicit false toggles must be honored")
	}
	if !(PoolHealthConfig{}).IsEnabled() || (PoolHealthConfig{Enabled: boolPtr(false)}).IsEnabled() {
		t.Fatal("pool_health enabled default/explicit toggle broken")
	}
}

func TestLoadFile(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(sampleYAML()), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Providers["redmadrouter"].APIKey != "r" {
		t.Fatal("env key not expanded")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestServerAPIKeyEnv(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	sample := sampleYAML()
	valid := strings.Replace(sample, "version: \"1\"", "version: \"1\"\nserver:\n  api_key: \"${TEST_CLIENT_KEY}\"", 1)
	t.Setenv("TEST_CLIENT_KEY", "client")
	cfg, err := Parse([]byte(valid))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.APIKey != "client" {
		t.Fatalf("server api key not expanded: %q", cfg.Server.APIKey)
	}
	literal := strings.Replace(sample, "version: \"1\"", "version: \"1\"\nserver:\n  api_key: \"hardcoded\"", 1)
	if _, err := Parse([]byte(literal)); err == nil || !strings.Contains(err.Error(), "server.api_key") {
		t.Fatalf("literal server key must fail, got %v", err)
	}
	missing := strings.Replace(sample, "version: \"1\"", "version: \"1\"\nserver:\n  api_key: \"${TEST_MISSING_KEY}\"", 1)
	t.Setenv("TEST_MISSING_KEY", "")
	if _, err := Parse([]byte(missing)); err == nil || !strings.Contains(err.Error(), "TEST_MISSING_KEY") {
		t.Fatalf("missing server key env must fail, got %v", err)
	}
}

func TestParseEdgeErrors(t *testing.T) {
	_, err := Parse([]byte(`version: "1"`))
	if err == nil || !strings.Contains(err.Error(), "providers must not be empty") {
		t.Fatalf("empty providers error = %v", err)
	}
	_, err = Parse([]byte("version: \"1\"\nproviders:\n  nil:\n"))
	if err == nil || !strings.Contains(err.Error(), "empty definition") {
		t.Fatalf("nil provider error = %v", err)
	}
}
