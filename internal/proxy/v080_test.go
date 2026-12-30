package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

func TestV080UpstreamBodyRewritesAndRateHints(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "up-key")
	bodies := make(chan map[string]any, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Errorf("decode upstream body: %v", err)
		}
		bodies <- m
		w.Header().Set("X-RateLimit-Remaining", "42")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		if stream, _ := m["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n"))
			_, _ = w.Write([]byte("data: [DONE]\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer up.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
providers:
  p:
    base_url: %q
    api_key: "${TEST_UPSTREAM_KEY}"
    currency: RUB
    models:
      dialect:
        upstream_name: dialect-up
        supports_stream_options: false
        param_dialect:
          max_tokens: max_completion_tokens
      normal:
        upstream_name: normal-up
aliases:
  a/dialect:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: dialect, priority: 1}]
  a/normal:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: normal, priority: 1}]
`, up.URL)
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(cfg, guard, nil).Handler())
	defer ts.Close()

	// Non-stream dialect request: max_tokens renamed.
	resp, body := doChat(t, ts.URL, `{"model":"a/dialect","max_tokens":77,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("non-stream dialect status=%d body=%s", resp.StatusCode, body)
	}
	got := <-bodies
	if got["model"] != "dialect-up" || got["max_completion_tokens"] != float64(77) {
		t.Fatalf("dialect rewrite body=%v", got)
	}
	if _, exists := got["max_tokens"]; exists {
		t.Fatalf("old max_tokens still present: %v", got)
	}
	if _, exists := got["stream_options"]; exists {
		t.Fatalf("non-stream request has stream_options: %v", got)
	}

	// Streaming dialect request: supports_stream_options=false disables injection.
	resp, body = doChat(t, ts.URL, `{"model":"a/dialect","stream":true,"max_tokens":55,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream dialect status=%d body=%s", resp.StatusCode, body)
	}
	got = <-bodies
	if got["model"] != "dialect-up" || got["max_completion_tokens"] != float64(55) {
		t.Fatalf("stream dialect body=%v", got)
	}
	if _, exists := got["stream_options"]; exists {
		t.Fatalf("supports_stream_options=false must skip injection: %v", got)
	}

	// Normal model keeps max_tokens and receives include_usage.
	resp, body = doChat(t, ts.URL, `{"model":"a/normal","stream":true,"max_tokens":33,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream normal status=%d body=%s", resp.StatusCode, body)
	}
	got = <-bodies
	if got["model"] != "normal-up" || got["max_tokens"] != float64(33) {
		t.Fatalf("normal body=%v", got)
	}
	if _, exists := got["max_completion_tokens"]; exists {
		t.Fatalf("unexpected rename on normal model: %v", got)
	}
	so, ok := got["stream_options"].(map[string]any)
	if !ok || so["include_usage"] != true {
		t.Fatalf("stream_options=%v", got["stream_options"])
	}

	stats := getStats(t, ts.URL)
	u := stats.ProviderUsage["p"]
	if u.RateLimitRemaining != "42" || u.RateLimitReset != "1700000000" {
		t.Fatalf("rate hints=%+v", u)
	}
}

func TestV080PerModelStreamIdleTimeoutOverride(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "up-key")
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(6 * time.Second):
		}
	}))
	defer up.Close()
	yml := fmt.Sprintf(`
version: "1"
server:
  stream_idle_timeout_sec: 30
  first_token_timeout_sec: 2
budget_guard:
  currency: RUB
providers:
  p:
    base_url: %q
    api_key: "${TEST_UPSTREAM_KEY}"
    currency: RUB
    models:
      m:
        upstream_name: m
        stream_idle_timeout_sec: 1
aliases:
  a/pool:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m, priority: 1}]
`, up.URL)
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(cfg, guard, nil).Handler())
	defer ts.Close()
	start := time.Now()
	resp, body := doChat(t, ts.URL, `{"model":"a/pool","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("per-model idle timeout not applied: elapsed=%v (server default is 30s)", elapsed)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d", hits.Load())
	}
}
