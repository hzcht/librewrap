package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type providerServer struct {
	srv    *httptest.Server
	calls  atomic.Int32
	mu     sync.Mutex
	models []string
}

func newProviderServer(t *testing.T, status int, body string, recordModels bool) *providerServer {
	t.Helper()
	ps := &providerServer{}
	ps.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ps.calls.Add(1)
		if recordModels {
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			model, _ := req["model"].(string)
			ps.mu.Lock()
			ps.models = append(ps.models, model)
			ps.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ps.srv.Close)
	return ps
}

func (ps *providerServer) seenModels() []string {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return append([]string{}, ps.models...)
}

func TestBalancedStrategySpreadsProvidersAndModelsWithinPriority(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, true)
	p2 := newProviderServer(t, 0, okBody, true)
	p3 := newProviderServer(t, 0, okBody, true)
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
      m2: {upstream_name: "m2"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m3: {upstream_name: "m3"}
  p3:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m4: {upstream_name: "m4"}
aliases:
  librewrap/free:
    type: pool
    strategy: balanced
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p1, model: m2, priority: 1}
      - {provider: p2, model: m3, priority: 1}
      - {provider: p3, model: m4, priority: 2}
`, p1.srv.URL, p2.srv.URL, p3.srv.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	var providers []string
	for i := 0; i < 4; i++ {
		resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, body)
		}
		providers = append(providers, resp.Header.Get("X-Librewrap-Provider"))
	}
	// Priority 1 providers p1/p2 get equal traffic; p1's two models split their share.
	if p1.calls.Load() != 2 || p2.calls.Load() != 2 || p3.calls.Load() != 0 {
		t.Fatalf("calls p1=%d p2=%d p3=%d providers=%v", p1.calls.Load(), p2.calls.Load(), p3.calls.Load(), providers)
	}
	p1Models := p1.seenModels()
	if len(p1Models) != 2 || p1Models[0] != "m1" || p1Models[1] != "m2" {
		t.Fatalf("p1 model spread = %v, want [m1 m2]", p1Models)
	}
}

func TestBalancedStrategyKeepsStickyPin(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, false)
	p2 := newProviderServer(t, 0, okBody, false)
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  librewrap/free:
    type: pool
    strategy: balanced
    sticky: {enabled: true, header: "X-Session-ID", fallback_to_client_hash: false, ttl_sec: 3600}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 1}
`, p1.srv.URL, p2.srv.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`
	resp, _ := doChat(t, ts.URL, body, map[string]string{"X-Session-ID": "s1"})
	if got := resp.Header.Get("X-Librewrap-Provider"); got != "p1" {
		t.Fatalf("first session provider = %q", got)
	}
	resp, _ = doChat(t, ts.URL, body, map[string]string{"X-Session-ID": "s1"})
	if got := resp.Header.Get("X-Librewrap-Provider"); got != "p1" {
		t.Fatalf("sticky session moved to %q", got)
	}
	resp, _ = doChat(t, ts.URL, body, map[string]string{"X-Session-ID": "s2"})
	if got := resp.Header.Get("X-Librewrap-Provider"); got != "p2" {
		t.Fatalf("new balanced session provider = %q, want p2", got)
	}
	if p1.calls.Load() != 2 || p2.calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1.calls.Load(), p2.calls.Load())
	}
}

func TestProviderProactiveDailyQuotaSkipsExhaustedProvider(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, false)
	p2 := newProviderServer(t, 0, okBody, false)
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 2
    models:
      m1: {upstream_name: "m1"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.srv.URL, p2.srv.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	now := base
	srv.clock = func() time.Time { return now }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	for i := 0; i < 2; i++ {
		resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" {
			t.Fatalf("request %d status=%d provider=%q body=%s", i, resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
		}
	}
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("quota-skipped request status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1.calls.Load() != 2 || p2.calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1.calls.Load(), p2.calls.Load())
	}
	stats := getStats(t, ts.URL)
	u := stats.ProviderUsage["p1"]
	if u.RequestsPerDay != 2 || u.MaxRequestsPerDay != 2 || u.DayResetsInSec <= 0 {
		t.Fatalf("provider usage p1 = %+v", u)
	}
	// Next UTC day resets the window and p1 is eligible again.
	now = base.Add(24 * time.Hour)
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" {
		t.Fatalf("next day status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
}

func TestProviderProactiveQuotaAllBlockedShortCircuits(t *testing.T) {
	p1 := newProviderServer(t, 0, `{"choices":[{"message":{"content":"ok"}}]}`, false)
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    max_requests_per_minute: 1
    models:
      m1: {upstream_name: "m1"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
`, p1.srv.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	srv.clock = func() time.Time { return now }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`
	resp, _ := doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d", resp.StatusCode)
	}
	resp, data := doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(data), "free_pool_exhausted") || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("blocked status=%d retry=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), data)
	}
	if resp.Header.Get("X-Librewrap-Attempts") != "0" {
		t.Fatalf("attempts = %q, want 0", resp.Header.Get("X-Librewrap-Attempts"))
	}
	if p1.calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", p1.calls.Load())
	}
	stats := getStats(t, ts.URL)
	if u := stats.ProviderUsage["p1"]; u.RequestsPerMinute != 1 || u.MaxRequestsPerMinute != 1 || u.MinuteResetsInSec <= 0 {
		t.Fatalf("provider usage = %+v", u)
	}
	now = now.Add(61 * time.Second)
	resp, _ = doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusOK || p1.calls.Load() != 2 {
		t.Fatalf("after reset status=%d calls=%d", resp.StatusCode, p1.calls.Load())
	}
}

func TestPhysicalFailureTriesOtherProvidersFirst(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1a: {upstream_name: "m1a"}
      m1b: {upstream_name: "m1b"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1a, priority: 1}
      - {provider: p1, model: m1b, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d (second model of failing provider must not run before other provider)", p1Calls.Load(), p2Calls.Load())
	}
}

func TestTimeoutFailureTriesOtherProvidersFirst(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n"))
		_, _ = w.Write([]byte("data: [DONE]\n"))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 1
  failover_deadline_sec: 5
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1a: {upstream_name: "m1a"}
      m1b: {upstream_name: "m1b"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1a, priority: 1}
      - {provider: p1, model: m1b, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}
