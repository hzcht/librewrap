package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewConfigDefaultsAndCapabilities(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	cfg, err := Parse([]byte(sampleYAML()))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.FailoverDeadlineSec != 45 || cfg.Server.PIDFile != "./data/librewrap.pid" {
		t.Fatalf("server defaults = %+v", cfg.Server)
	}
	if !cfg.PoolHealth.ShouldEjectOnPaidUsage() {
		t.Fatal("eject_on_paid_usage must default on")
	}
	if !cfg.Providers["aitunnel"].Models["free-a"].ToolsSupported() {
		t.Fatal("supports_tools must default to true")
	}
	cfg.Providers["aitunnel"].Models["free-a"].SupportsTools = boolPtr(false)
	if cfg.Providers["aitunnel"].Models["free-a"].ToolsSupported() {
		t.Fatal("explicit false supports_tools must be honored")
	}
}

func TestAPIKeysExpansionAndValidation(t *testing.T) {
	t.Setenv("TEST_REDMAD_KEY", "r")
	t.Setenv("TEST_KEY_1", "k1")
	t.Setenv("TEST_KEY_2", "k2")
	raw := strings.Replace(sampleYAML(), `api_key: "${TEST_AITUNNEL_KEY}"`, "api_keys:\n      - \"${TEST_KEY_1}\"\n      - \"${TEST_KEY_2}\"\n      - \"${TEST_KEY_1}\"", 1)
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse api_keys: %v", err)
	}
	keys := cfg.Providers["aitunnel"].EffectiveAPIKeys()
	if len(keys) != 2 || keys[0] != "k1" || keys[1] != "k2" || cfg.Providers["aitunnel"].APIKey != "k1" {
		t.Fatalf("effective keys = %v, primary = %q", keys, cfg.Providers["aitunnel"].APIKey)
	}
	literal := strings.Replace(raw, `"${TEST_KEY_2}"`, "sk-literal", 1)
	if _, err := Parse([]byte(literal)); err == nil || !strings.Contains(err.Error(), "api_keys[1]") {
		t.Fatalf("literal api_keys must fail, got %v", err)
	}
	missing := strings.Replace(raw, `"${TEST_KEY_2}"`, `"${TEST_KEY_MISSING}"`, 1)
	if _, err := Parse([]byte(missing)); err == nil || !strings.Contains(err.Error(), "TEST_KEY_MISSING") {
		t.Fatalf("missing api_keys env must fail, got %v", err)
	}
}

func TestParseWithLookupForReload(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "old")
	t.Setenv("TEST_REDMAD_KEY", "r")
	lookup := func(name string) (string, bool) {
		switch name {
		case "TEST_AITUNNEL_KEY":
			return "rotated", true
		case "TEST_REDMAD_KEY":
			return "r", true
		default:
			return os.LookupEnv(name)
		}
	}
	cfg, err := ParseWithLookup([]byte(sampleYAML()), lookup)
	if err != nil {
		t.Fatalf("ParseWithLookup: %v", err)
	}
	if cfg.Providers["aitunnel"].APIKey != "rotated" {
		t.Fatal("custom lookup not used")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(sampleYAML()), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadWithLookup(path, lookup)
	if err != nil || cfg.Providers["aitunnel"].APIKey != "rotated" {
		t.Fatalf("LoadWithLookup = %v, %v", cfg, err)
	}
}

func TestValidateNewFields(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"failover deadline", func(c *Config) { c.Server.FailoverDeadlineSec = 0 }, "timeouts must be positive"},
		{"max in flight", func(c *Config) { c.Providers["aitunnel"].MaxInFlight = -1 }, "max_in_flight"},
		{"no keys", func(c *Config) { c.Providers["aitunnel"].APIKey = "" }, "api_key or api_keys"},
		{"negative context", func(c *Config) { c.Providers["aitunnel"].Models["free-a"].ContextWindow = -1 }, "context_window"},
		{"negative alias context", func(c *Config) { c.Aliases["librewrap/free"].ContextWindow = -1 }, "context_window"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			tc.mutate(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
	if (PoolHealthConfig{EjectOnPaidUsage: boolPtr(false)}).ShouldEjectOnPaidUsage() {
		t.Fatal("explicit false eject must be honored")
	}
}
