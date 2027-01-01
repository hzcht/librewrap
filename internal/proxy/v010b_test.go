package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPerRequestProviderFilterHeaders(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, false)
	p2 := newProviderServer(t, 0, okBody, false)
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m, priority: 1}
      - {provider: p2, model: m, priority: 2}
`, p1.srv.URL, p2.srv.URL)
	srv, _, _ := newFlowProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Librewrap-Exclude-Providers": "p1"})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("exclude p1: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Librewrap-Only-Providers": " p2 "})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("only p2: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Librewrap-Only-Providers": "ghost"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "provider_filtered_out") {
		t.Fatalf("unknown only filter: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Librewrap-Exclude-Providers": "p1,p2"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "provider_filtered_out") {
		t.Fatalf("exclude all: status=%d body=%s", resp.StatusCode, body)
	}
	if p1.calls.Load() != 0 || p2.calls.Load() != 2 {
		t.Fatalf("upstream calls p1=%d p2=%d, want 0/2", p1.calls.Load(), p2.calls.Load())
	}
}

func TestExcludingPinnedProviderRepins(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, false)
	p2 := newProviderServer(t, 0, okBody, false)
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky:
      enabled: true
      header: "X-Session-ID"
      fallback_to_client_hash: false
      ttl_sec: 3600
    pool:
      - {provider: p1, model: m, priority: 1}
      - {provider: p2, model: m, priority: 2}
`, p1.srv.URL, p2.srv.URL)
	srv, _, _ := newFlowProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	headers := map[string]string{"X-Session-ID": "s1"}
	body := `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`

	resp, data := doChat(t, ts.URL, body, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" {
		t.Fatalf("first request: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), data)
	}
	exclude := map[string]string{"X-Session-ID": "s1", "X-Librewrap-Exclude-Providers": "p1"}
	resp, data = doChat(t, ts.URL, body, exclude)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("excluded pin: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), data)
	}
	resp, data = doChat(t, ts.URL, body, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("re-pinned request: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), data)
	}
	if p1.calls.Load() != 1 || p2.calls.Load() != 2 {
		t.Fatalf("upstream calls p1=%d p2=%d, want 1/2", p1.calls.Load(), p2.calls.Load())
	}
}

func TestPerRequestFallbackNoneDisablesPoolFailover(t *testing.T) {
	var p1Hits, p2Hits atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer p2.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m, priority: 1}
      - {provider: p2, model: m, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`

	resp, data := doChat(t, ts.URL, body, map[string]string{"X-Librewrap-Fallback": "none"})
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("fallback none: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), data)
	}
	if p1Hits.Load() != 1 || p2Hits.Load() != 0 {
		t.Fatalf("fallback none hits p1=%d p2=%d, want 1/0", p1Hits.Load(), p2Hits.Load())
	}
	resp, data = doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusOK || p2Hits.Load() != 1 {
		t.Fatalf("normal failover: status=%d p2=%d body=%s", resp.StatusCode, p2Hits.Load(), data)
	}
}

func TestPerRequestFallbackNoneDisablesLadderEscalation(t *testing.T) {
	var freeHits, cheapHits atomic.Int32
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		freeHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer free.Close()
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"cheap"}}]}`))
	}))
	defer cheap.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  free:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  cheap:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  free-only:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool: [{provider: free, model: m, priority: 1}]
  cheap-only:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool: [{provider: cheap, model: m, priority: 1}]
  auto:
    type: ladder
    tiers: [free-only, cheap-only]
`, free.URL, cheap.URL)
	srv, _, _ := newFlowProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`

	resp, data := doChat(t, ts.URL, body, map[string]string{"X-Librewrap-Fallback": "none"})
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("fallback none ladder: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), data)
	}
	if freeHits.Load() != 1 || cheapHits.Load() != 0 {
		t.Fatalf("fallback none ladder hits free=%d cheap=%d, want 1/0", freeHits.Load(), cheapHits.Load())
	}
	resp, data = doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusOK || cheapHits.Load() != 1 {
		t.Fatalf("normal ladder: status=%d cheap=%d body=%s", resp.StatusCode, cheapHits.Load(), data)
	}
}

func TestPerKeyUsageCountersInStats(t *testing.T) {
	t.Setenv("KEY_ONE", "key-one")
	t.Setenv("KEY_TWO", "key-two")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5},"auth":%q}`, r.Header.Get("Authorization"))
	}))
	defer upstream.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p:
    base_url: %q
    api_keys: ["${KEY_ONE}", "${KEY_TWO}"]
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool: [{provider: p, model: m, priority: 1}]
`, upstream.URL)
	srv, _, _ := newFlowProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	for i := 0; i < 2; i++ {
		resp, body := doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, body)
		}
	}
	stats := getStats(t, ts.URL)
	if stats.KeyUsage == nil {
		t.Fatal("missing key_usage in /stats")
	}
	report, ok := stats.KeyUsage["p"]
	if !ok || report.Day == "" {
		t.Fatalf("key_usage report = %+v", stats.KeyUsage)
	}
	for _, slot := range []string{"0", "1"} {
		got, ok := report.Keys[slot]
		if !ok {
			t.Fatalf("missing key slot %q: %+v", slot, report.Keys)
		}
		if got.Attempts != 1 || got.Requests != 1 || got.Errors != 0 || got.PromptTokens != 10 || got.CompletionTokens != 5 {
			t.Fatalf("key slot %s counters = %+v", slot, got)
		}
	}
}
