package config

import "testing"

func TestExplicitKeylessProvider(t *testing.T) {
	base := `
version: "1"
budget_guard: {currency: RUB}
providers:
  public:
    base_url: "https://example.invalid/v1"
    keyless: true
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: public, model: m}]
`
	cfg, err := Parse([]byte(base))
	if err != nil {
		t.Fatalf("explicit keyless provider must validate: %v", err)
	}
	if !cfg.Providers["public"].Keyless || len(cfg.Providers["public"].EffectiveAPIKeys()) != 0 {
		t.Fatalf("provider state = %+v", cfg.Providers["public"])
	}
	if _, err := Parse([]byte(`
version: "1"
budget_guard: {currency: RUB}
providers:
  public:
    base_url: "https://example.invalid/v1"
    keyless: true
    api_key: "${KEYLESS_TEST_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a:
    type: pool
    pool: [{provider: public, model: m}]
`)); err == nil {
		t.Fatal("keyless combined with api_key must fail")
	}
}
