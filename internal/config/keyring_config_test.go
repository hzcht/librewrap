package config

import (
	"strings"
	"testing"
)

func TestKeyringReferenceSyntaxValidation(t *testing.T) {
	makeYAML := func(ref string) []byte {
		return []byte(`version: "1"
budget_guard: {currency: RUB}
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "` + ref + `"
    models:
      m: {upstream_name: m}
aliases:
  a:
    type: pool
    pool: [{provider: p, model: m}]
`)
	}
	if _, err := Parse(makeYAML("keyring:")); err == nil || !strings.Contains(err.Error(), "keyring reference is empty") {
		t.Fatalf("empty keyring ref err = %v", err)
	}
	if _, err := Parse(makeYAML("keyring:bad ref")); err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("whitespace keyring ref err = %v", err)
	}
}
