package config

import "testing"

func TestLocalRuntimeConfig(t *testing.T) {
	local := `
version: "1"
budget_guard: {currency: RUB}
providers:
  ollama:
    base_url: "http://127.0.0.1:11434/v1"
    runtime: ollama
    models:
      qwen: {upstream_name: "qwen2.5-coder:7b"}
aliases:
  librewrap/local:
    type: direct
    provider: ollama
    model: qwen
    fallback_policy: {enabled: false}
`
	cfg, err := Parse([]byte(local))
	if err != nil {
		t.Fatalf("keyless loopback provider must validate: %v", err)
	}
	if got := cfg.Providers["ollama"].EffectiveAPIKeys(); len(got) != 0 {
		t.Fatalf("local provider keys = %v", got)
	}
	if _, err := Parse([]byte(`
version: "1"
budget_guard: {currency: RUB}
providers:
  remote:
    base_url: "https://example.invalid/v1"
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: remote, model: m}]
`)); err == nil {
		t.Fatal("remote provider without api_key must fail")
	}
	if _, err := Parse([]byte(`
version: "1"
budget_guard: {currency: RUB}
providers:
  local:
    base_url: "https://example.invalid/v1"
    runtime: ollama
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: local, model: m}]
`)); err == nil {
		t.Fatal("local runtime with non-loopback base_url must fail")
	}
	if _, err := Parse([]byte(`
version: "1"
budget_guard: {currency: RUB}
providers:
  local:
    base_url: "http://localhost:11434/v1"
    runtime: unknown
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: local, model: m}]
`)); err == nil {
		t.Fatal("unknown runtime must fail")
	}
	for _, raw := range []string{"http://127.0.0.1:11434/v1", "http://[::1]:11434/v1", "http://localhost:11434/v1"} {
		if !isLoopbackBaseURL(raw) {
			t.Fatalf("%s should be loopback", raw)
		}
	}
	for _, raw := range []string{"https://example.invalid/v1", "not a url"} {
		if isLoopbackBaseURL(raw) {
			t.Fatalf("%s should not be loopback", raw)
		}
	}
}
