package proxy

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

func assertLogLinesUniqueRequestID(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		if strings.Count(line, `"request_id"`) > 1 {
			t.Fatalf("duplicate request_id attribute in log line:\n%s", line)
		}
		out = append(out, entry)
	}
	return out
}

func TestRequestLogsAttemptFailureAndSingleRequestID(t *testing.T) {
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer limited.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer good.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  slow:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
  good:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  a/ok:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: slow, model: m1, priority: 1}
      - {provider: good, model: m2, priority: 2}
`, limited.URL, good.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/ok","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "good" {
		t.Fatalf("status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	entries := assertLogLinesUniqueRequestID(t, logBuf.String())
	var failed, completed map[string]any
	for _, e := range entries {
		switch e["msg"] {
		case "attempt failed":
			failed = e
		case "request completed":
			completed = e
		}
	}
	if failed == nil {
		t.Fatalf("missing attempt failed log:\n%s", logBuf.String())
	}
	if failed["provider"] != "slow" || failed["model"] != "m1" || failed["status"] != float64(429) ||
		failed["class"] != rateLimitedReason || failed["duration_ms"] == nil || failed["request_id"] == "" {
		t.Fatalf("attempt failed attrs = %+v", failed)
	}
	if completed == nil || completed["status"] != float64(200) || completed["attempts"] != float64(2) ||
		completed["provider"] != "good" || completed["request_id"] == "" {
		t.Fatalf("request completed attrs = %+v", completed)
	}
}

func TestRequestLogsFailureSummaryFields(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer failing.Close()
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
	}))
	defer unavailable.Close()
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
  a/fail:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, failing.URL, unavailable.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/fail","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	entries := assertLogLinesUniqueRequestID(t, logBuf.String())
	failedCount := 0
	var completed map[string]any
	for _, e := range entries {
		if e["msg"] == "attempt failed" {
			failedCount++
			if e["class"] != upstreamErrorReason || e["duration_ms"] == nil {
				t.Fatalf("attempt failed attrs = %+v", e)
			}
		}
		if e["msg"] == "request completed" {
			completed = e
		}
	}
	if failedCount != 2 {
		t.Fatalf("attempt failed count = %d, logs:\n%s", failedCount, logBuf.String())
	}
	if completed == nil || completed["error_code"] != "upstream_unavailable" ||
		completed["last_error_class"] != upstreamErrorReason || completed["last_upstream_status"] != float64(503) {
		t.Fatalf("request completed attrs = %+v", completed)
	}
}

func TestProviderWideQuotaCooldownSkipsAllModels(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"free_tier_limit_reached; reset in 3600 seconds"}}`))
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
  q:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      mq1: {upstream_name: "mq1"}
      mq2: {upstream_name: "mq2"}
  h:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      mh: {upstream_name: "mh"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: q, model: mq1, priority: 1}
      - {provider: q, model: mq2, priority: 2}
      - {provider: h, model: mh, priority: 3}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"one"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "h" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first: status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"two"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("second: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 2 {
		t.Fatalf("provider-wide quota was not enforced: p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
	stats := getStats(t, ts.URL)
	cd := stats.ProviderCooldowns["q"]
	if cd.Reason != quotaExhaustedReason || cd.CoolingUntil == "" || cd.RetryAfterSec < 3000 || cd.LastStatus != http.StatusTooManyRequests {
		t.Fatalf("provider cooldown = %+v", cd)
	}
	if len(stats.Cooldowns) != 1 || stats.Cooldowns[0].Reason != quotaExhaustedReason || stats.Cooldowns[0].CoolingUntil == "" {
		t.Fatalf("candidate cooldown = %+v", stats.Cooldowns)
	}
}

func TestProviderWideKeyInvalidCooldown(t *testing.T) {
	var p1Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
  bad:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
      m2: {upstream_name: "m2"}
  good:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m3: {upstream_name: "m3"}
aliases:
  a/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: bad, model: m1, priority: 1}
      - {provider: bad, model: m2, priority: 2}
      - {provider: good, model: m3, priority: 3}
`, p1.URL, p2.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	for i := 0; i < 2; i++ {
		resp, body := doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "good" {
			t.Fatalf("request %d: status=%d provider=%q body=%s", i, resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
		}
	}
	if p1Calls.Load() != 1 {
		t.Fatalf("provider with invalid key was retried: calls=%d", p1Calls.Load())
	}
	if !strings.Contains(logBuf.String(), `"class":"key_invalid"`) {
		t.Fatalf("missing key_invalid failure class:\n%s", logBuf.String())
	}
	stats := getStats(t, ts.URL)
	if cd := stats.ProviderCooldowns["bad"]; cd.Reason != keyInvalidReason || cd.LastStatus != http.StatusUnauthorized || cd.CoolingUntil == "" {
		t.Fatalf("provider cooldown = %+v", cd)
	}
}

func TestStreamIdleTimeoutCountsBreakAndCoolsCandidate(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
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
  stream_idle_timeout_sec: 1
  first_token_timeout_sec: 2
  failover_deadline_sec: 5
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
  a/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	streamBody := `{"model":"a/free","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	for i := 0; i < 2; i++ {
		start := time.Now()
		resp, body := doChat(t, ts.URL, streamBody, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
			t.Fatalf("request %d: status=%d provider=%q attempts=%q body=%s", i, resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("request %d stalled %v despite 1s idle timeout", i, time.Since(start))
		}
	}
	if p2Calls.Load() != 0 {
		t.Fatalf("mid-stream failure must not retry p2: calls=%d", p2Calls.Load())
	}
	stats := getStats(t, ts.URL)
	if stats.StreamBreaksTotal != 2 || stats.Aliases["a/free"].StreamBreaks != 2 || stats.Providers["p1"].StreamBreaks != 2 {
		t.Fatalf("stream break stats = total=%d aliases=%+v providers=%+v", stats.StreamBreaksTotal, stats.Aliases["a/free"], stats.Providers["p1"])
	}
	if len(stats.RecentRequests) == 0 || !stats.RecentRequests[0].StreamBreak {
		t.Fatalf("recent request missing stream_break: %+v", stats.RecentRequests)
	}
	if len(stats.Cooldowns) != 1 || stats.Cooldowns[0].Reason != timeoutReason || !stats.Cooldowns[0].Cooling {
		t.Fatalf("candidate not cooled after repeated stream breaks: %+v", stats.Cooldowns)
	}
	logs := logBuf.String()
	for _, want := range []string{`"provider":"p1"`, `"model":"m1"`, `"alias":"a/free"`, `"class":"timeout"`, `"stream_break":true`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("stream warn missing %q:\n%s", want, logs)
		}
	}
	resp, body := doChat(t, ts.URL, streamBody, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("after cooling: status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestReloadNoOpSkipsAndChangedLogsSections(t *testing.T) {
	t.Setenv("FLOW_KEY", "flow-key")
	yaml := `
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	cfg1, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg1.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{StoragePath: cfg1.BudgetGuard.StoragePath, Currency: cfg1.BudgetGuard.Currency})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	var logBuf strings.Builder
	srv := New(cfg1, guard, slog.New(slog.NewJSONHandler(&logBuf, nil)))
	oldLoaded := srv.currentState().loadedAt
	cfg2, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse2: %v", err)
	}
	cfg2.BudgetGuard.StoragePath = cfg1.BudgetGuard.StoragePath
	if err := srv.Reload(cfg2); err != nil {
		t.Fatalf("no-op reload: %v", err)
	}
	if !srv.currentState().loadedAt.Equal(oldLoaded) {
		t.Fatal("no-op reload must not replace loadedAt")
	}
	if !strings.Contains(logBuf.String(), `"msg":"config reload skipped"`) || !strings.Contains(logBuf.String(), `"reason":"no_changes"`) {
		t.Fatalf("missing no-op log: %s", logBuf.String())
	}
	changedYAML := yaml + `
  a/two:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	cfg3, err := config.Parse([]byte(changedYAML))
	if err != nil {
		t.Fatalf("parse3: %v", err)
	}
	cfg3.BudgetGuard.StoragePath = cfg1.BudgetGuard.StoragePath
	if err := srv.Reload(cfg3); err != nil {
		t.Fatalf("changed reload: %v", err)
	}
	if srv.currentState().cfg != cfg3 {
		t.Fatal("changed reload must swap the active config")
	}
	if !strings.Contains(logBuf.String(), `"changed":"aliases"`) {
		t.Fatalf("missing changed sections log: %s", logBuf.String())
	}
}
