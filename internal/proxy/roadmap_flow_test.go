package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

func newFlowProxy(t *testing.T, yaml string) (*Server, *budget.Guard, *bytes.Buffer) {
	t.Helper()
	t.Setenv("FLOW_KEY", "flow-key")
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	return New(cfg, guard, logger), guard, &logBuf
}

func TestQuotaExhaustionLongCooldownAndProviderSkip(t *testing.T) {
	var quotaCalls, goodCalls atomic.Int32
	quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		quotaCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"free_tier_limit_reached; reset in 3600 seconds"}}`))
	}))
	defer quotaSrv.Close()
	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		goodCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`))
	}))
	defer goodSrv.Close()
	yaml := fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 2
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  q:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      mq: {upstream_name: "mq-up", cost_per_1m_input: 0, cost_per_1m_output: 0}
  h:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      mh: {upstream_name: "mh-up", cost_per_1m_input: 0, cost_per_1m_output: 0}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: q, model: mq, priority: 1}
      - {provider: h, model: mh, priority: 2}
`, quotaSrv.URL, goodSrv.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "h" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first chat: status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if quotaCalls.Load() != 1 || goodCalls.Load() != 1 {
		t.Fatalf("calls quota=%d good=%d", quotaCalls.Load(), goodCalls.Load())
	}
	stats := getStats(t, ts.URL)
	if stats.QuotaExhaustedTotal != 1 || stats.Aliases["librewrap/free"].Requests != 1 {
		t.Fatalf("stats quota=%d aliases=%+v", stats.QuotaExhaustedTotal, stats.Aliases)
	}
	if stats.Providers["q"].QuotaExhausted != 1 || stats.Providers["q"].Errors != 1 || stats.Providers["h"].Requests != 1 {
		t.Fatalf("provider counters q=%+v h=%+v", stats.Providers["q"], stats.Providers["h"])
	}
	if len(stats.Cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v", stats.Cooldowns)
	}
	cd := stats.Cooldowns[0]
	if cd.Provider != "q" || cd.Model != "mq" || !cd.Cooling || cd.Reason != quotaExhaustedReason || cd.RetryAfterSec < 3000 {
		t.Fatalf("quota cooldown = %+v", cd)
	}
	if len(stats.RecentRequests) != 1 {
		t.Fatalf("recent = %+v", stats.RecentRequests)
	}
	rec := stats.RecentRequests[0]
	if rec.Provider != "h" || rec.Model != "mh" || rec.Attempts != 2 || rec.Status != 200 || rec.PromptTokens != 4 || rec.CompletionTokens != 2 || rec.Route != "env" {
		t.Fatalf("recent entry = %+v", rec)
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"again"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("second chat: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if quotaCalls.Load() != 1 {
		t.Fatalf("cooling quota candidate called again: %d", quotaCalls.Load())
	}
}

func TestOtherProvidersFirstOn429AndSoftDeprio(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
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
      m1a: {upstream_name: "m1a-up"}
      m1b: {upstream_name: "m1b-up"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2-up"}
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1a, priority: 1}
      - {provider: p1, model: m1b, priority: 2}
      - {provider: p2, model: m2, priority: 3}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"one"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first: status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d (p1 second candidate must be skipped in favor of p2)", p1Calls.Load(), p2Calls.Load())
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"two"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("second: status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1Calls.Load() != 1 {
		t.Fatalf("deprioritized provider called again: %d", p1Calls.Load())
	}
}

func TestAuthFailureSkipsProviderCandidates(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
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
      - {provider: p1, model: m1b, priority: 2}
      - {provider: p2, model: m2, priority: 3}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestCapability400RetriesAndCoolsCandidate(t *testing.T) {
	var p1Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"input too long"}}`))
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
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	stats := getStats(t, ts.URL)
	if len(stats.Cooldowns) != 1 || stats.Cooldowns[0].Provider != "p1" || stats.Cooldowns[0].LastStatus != 400 || !stats.Cooldowns[0].Cooling {
		t.Fatalf("cooldowns = %+v", stats.Cooldowns)
	}
	resp, _ = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"next"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("second: status=%d attempts=%q", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"))
	}
	if p1Calls.Load() != 1 {
		t.Fatalf("p1 calls = %d", p1Calls.Load())
	}
}

func TestFailoverDeadlineExhausted(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"late"}}]}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
server:
  failover_deadline_sec: 1
  first_token_timeout_sec: 2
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
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	start := time.Now()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 0 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
	if elapsed < 900*time.Millisecond || elapsed > 1400*time.Millisecond {
		t.Fatalf("elapsed = %v, want about 1s failover deadline", elapsed)
	}
}

func TestCapabilitiesFailFastAndToolsFiltering(t *testing.T) {
	var narrowCalls, noToolsCalls, bigCalls atomic.Int32
	var sawTools atomic.Bool
	var sawModel atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		model, _ := req["model"].(string)
		sawModel.Store(model)
		if _, ok := req["tools"].([]any); ok {
			sawTools.Store(true)
		}
		switch model {
		case "narrow-up":
			narrowCalls.Add(1)
		case "notools-up":
			noToolsCalls.Add(1)
		case "big-up":
			bigCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, model)
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      narrow: {upstream_name: "narrow-up", context_window: 40}
      notools: {upstream_name: "notools-up", supports_tools: false}
      big: {upstream_name: "big-up", context_window: 100000, max_output_tokens: 4096}
aliases:
  librewrap/narrow:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: narrow}]
  librewrap/notools:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: notools}]
  librewrap/mixed:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p, model: notools, priority: 1}
      - {provider: p, model: big, priority: 2}
  librewrap/direct-narrow:
    type: direct
    provider: p
    model: narrow
`, upstream.URL)
	srv, guard, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	longMsg := strings.Repeat("x", 300)
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/narrow","messages":[{"role":"user","content":"`+longMsg+`"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "context_length_exceeded") {
		t.Fatalf("narrow: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/notools","tools":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "no_tools_capable_model") {
		t.Fatalf("notools: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/direct-narrow","messages":[{"role":"user","content":"`+longMsg+`"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "context_length_exceeded") {
		t.Fatalf("direct narrow: status=%d body=%s", resp.StatusCode, body)
	}
	if narrowCalls.Load() != 0 || noToolsCalls.Load() != 0 {
		t.Fatalf("filtered candidates were called: narrow=%d notools=%d", narrowCalls.Load(), noToolsCalls.Load())
	}
	if spent := guard.Status().SpentToday; spent != 0 {
		t.Fatalf("direct fail-fast spent %v", spent)
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/mixed","tools":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p" || resp.Header.Get("X-Librewrap-Model") != "big" {
		t.Fatalf("mixed tools: status=%d model=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Model"), body)
	}
	if !sawTools.Load() || sawModel.Load() != "big-up" {
		t.Fatalf("mixed tools upstream saw tools=%v model=%v", sawTools.Load(), sawModel.Load())
	}
	resp, body = doChat(t, ts.URL, `{"model":"librewrap/mixed","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Model") != "notools" {
		t.Fatalf("mixed plain: status=%d model=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Model"), body)
	}
	stats := getStats(t, ts.URL)
	errorCodes := map[string]bool{}
	for _, rec := range stats.RecentRequests {
		errorCodes[rec.ErrorCode] = true
	}
	if !errorCodes["context_length_exceeded"] || !errorCodes["no_tools_capable_model"] {
		t.Fatalf("recent error codes = %+v", stats.RecentRequests)
	}
	if !strings.Contains(logBuf.String(), "context_length_exceeded") || !strings.Contains(logBuf.String(), "no_tools_capable_model") {
		t.Fatalf("logs missing preflight error codes:\n%s", logBuf.String())
	}
}
