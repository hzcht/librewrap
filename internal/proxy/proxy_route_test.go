package proxy

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

func newRouteProxy(t *testing.T, rawYAML string) *Server {
	t.Helper()
	t.Setenv("TEST_ROUTE_KEY", "route-key")
	cfg, err := config.Parse([]byte(rawYAML))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath:  filepath.Join(t.TempDir(), "usage.json"),
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	return New(cfg, guard, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func routeConfigYAML(globalProxy, providerProxy, baseURL string) string {
	providerProxyLine := ""
	if providerProxy != "" {
		providerProxyLine = fmt.Sprintf("    proxy_url: %q\n", providerProxy)
	}
	globalProxySection := ""
	if globalProxy != "" {
		globalProxySection = fmt.Sprintf("proxy:\n  url: %q\n", globalProxy)
	}
	return fmt.Sprintf(`
version: "1"
%sproviders:
  p:
    base_url: %q
    api_key: "${TEST_ROUTE_KEY}"
%s    models:
      m:
        upstream_name: "up"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    pool:
      - provider: p
        model: m
        priority: 1
`, globalProxySection, baseURL, providerProxyLine)
}

func newFakeProxy(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"via-proxy"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestExplicitProxyRoutesProviderTraffic(t *testing.T) {
	fakeProxy, calls := newFakeProxy(t)
	srv := newRouteProxy(t, routeConfigYAML(fakeProxy.URL, "", "http://upstream.invalid/v1"))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "via-proxy") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("proxy calls = %d, want 1", calls.Load())
	}
}

func TestProviderProxyDirectBypassesGlobalProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"direct"}}]}`))
	}))
	defer upstream.Close()

	srv := newRouteProxy(t, routeConfigYAML("http://127.0.0.1:1", "direct", upstream.URL+"/v1"))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "direct") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestProviderProxyOverridesGlobalProxy(t *testing.T) {
	fakeProxy, calls := newFakeProxy(t)
	srv := newRouteProxy(t, routeConfigYAML("http://127.0.0.1:1", fakeProxy.URL, "http://upstream.invalid/v1"))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "via-proxy") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("proxy calls = %d, want 1", calls.Load())
	}
}
