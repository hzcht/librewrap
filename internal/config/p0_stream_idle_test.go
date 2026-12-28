package config

import "testing"

func TestStreamIdleTimeoutDefaultAndValidation(t *testing.T) {
	cfg := validConfig(t)
	if cfg.Server.StreamIdleTimeoutSec != 90 {
		t.Fatalf("stream idle default = %d, want 90", cfg.Server.StreamIdleTimeoutSec)
	}
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	parsed, err := Parse([]byte(sampleYAML()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	parsed.Server.StreamIdleTimeoutSec = 0
	if err := parsed.Validate(); err == nil {
		t.Fatal("zero stream_idle_timeout_sec must be rejected")
	}
}
