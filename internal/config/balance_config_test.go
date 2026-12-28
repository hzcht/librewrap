package config

import (
	"strings"
	"testing"
)

func TestProviderQuotaFieldsAndBalancedStrategyValidation(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	cfg, err := Parse([]byte(sampleYAML()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Aliases["librewrap/free"].Strategy != "round_robin" {
		t.Fatalf("default pool strategy = %q", cfg.Aliases["librewrap/free"].Strategy)
	}
	if cfg.Providers["aitunnel"].MaxRequestsPerMinute != 0 || cfg.Providers["aitunnel"].MaxRequestsPerDay != 0 {
		t.Fatalf("default provider quotas must be zero: %+v", cfg.Providers["aitunnel"])
	}
	cfg.Aliases["librewrap/free"].Strategy = "balanced"
	cfg.Providers["aitunnel"].MaxRequestsPerMinute = 10
	cfg.Providers["aitunnel"].MaxRequestsPerDay = 100
	if err := cfg.Validate(); err != nil {
		t.Fatalf("balanced strategy and quotas must validate: %v", err)
	}
	cfg.Providers["aitunnel"].MaxRequestsPerMinute = -1
	cfg.Providers["aitunnel"].MaxRequestsPerDay = -1
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "max_requests_per_minute") || !strings.Contains(err.Error(), "max_requests_per_day") {
		t.Fatalf("negative provider quotas must be rejected: %v", err)
	}
}
