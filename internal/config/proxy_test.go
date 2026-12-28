package config

import (
	"strings"
	"testing"
)

func TestProxyConfigAndProviderOverride(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	t.Setenv("TEST_PROXY_URL", "socks5://127.0.0.1:1080")
	raw := strings.Replace(sampleYAML(), "version: \"1\"",
		"version: \"1\"\nproxy:\n  url: \"${TEST_PROXY_URL}\"", 1)
	raw = strings.Replace(raw, "base_url: \"https://redmad.example/v1\"",
		"base_url: \"https://redmad.example/v1\"\n    proxy_url: \"direct\"", 1)
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Proxy.URL != "socks5://127.0.0.1:1080" {
		t.Fatalf("proxy.url = %q", cfg.Proxy.URL)
	}
	if got := cfg.ProxyFor(cfg.Providers["aitunnel"]); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("aitunnel proxy = %q", got)
	}
	if got := cfg.ProxyFor(cfg.Providers["redmadrouter"]); got != "direct" {
		t.Fatalf("redmadrouter proxy = %q", got)
	}
	if got := cfg.ProxyFor(nil); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("nil provider proxy = %q", got)
	}
}

func TestProxyConfigRejectsBadRoutes(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	for _, route := range []string{
		"ftp://127.0.0.1:21",
		"http://",
		"http://127.0.0.1:8080/path",
		"http://127.0.0.1:8080?x=1",
		"127.0.0.1:8080",
	} {
		raw := strings.Replace(sampleYAML(), "version: \"1\"",
			"version: \"1\"\nproxy:\n  url: "+`"`+route+`"`, 1)
		if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), "proxy.url") {
			t.Fatalf("proxy.url %q: expected error, got %v", route, err)
		}
	}
	raw := strings.Replace(sampleYAML(), "base_url: \"https://redmad.example/v1\"",
		"base_url: \"https://redmad.example/v1\"\n    proxy_url: \"bogus\"", 1)
	if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), "proxy_url") {
		t.Fatalf("provider proxy_url: expected error, got %v", err)
	}
}

func TestProxyConfigMissingEnv(t *testing.T) {
	t.Setenv("TEST_AITUNNEL_KEY", "a")
	t.Setenv("TEST_REDMAD_KEY", "r")
	t.Setenv("TEST_PROXY_URL", "")
	raw := strings.Replace(sampleYAML(), "version: \"1\"",
		"version: \"1\"\nproxy:\n  url: \"${TEST_PROXY_URL}\"", 1)
	if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), "TEST_PROXY_URL") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}
