package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func (errReadCloser) Close() error             { return nil }

func TestPreflightLoggingAllExits(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 0.001, monthly: 10}
  assumed_max_output_tokens: 100
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m-up", cost_per_1m_input: 0, cost_per_1m_output: 0}
  paid:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      ds: {upstream_name: "ds-up", cost_per_1m_input: 1000, cost_per_1m_output: 1000}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
  premium:
    type: direct
    provider: paid
    model: ds
    budget_guard_enforced: true
`, upstream.URL, upstream.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if resp, body := doChat(t, ts.URL, `{bad`, nil); resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_json") {
		t.Fatalf("invalid json: %d %s", resp.StatusCode, body)
	}
	// Body read failure through the direct handler (invalid_body).
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Body = errReadCloser{}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_body") {
		t.Fatalf("invalid body: %d %s", rec.Code, rec.Body.String())
	}
	if resp, body := doChat(t, ts.URL, `{"model":"nope","messages":[]}`, nil); resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "model_not_found") {
		t.Fatalf("model not found: %d %s", resp.StatusCode, body)
	}
	if resp, body := doChat(t, ts.URL, `{"model":"premium","messages":[{"role":"user","content":"hi"}]}`, nil); resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(string(body), "payment_required") {
		t.Fatalf("budget: %d %s", resp.StatusCode, body)
	}

	stats := getStats(t, ts.URL)
	byCode := map[string]recentRequest{}
	for _, r := range stats.RecentRequests {
		byCode[r.ErrorCode] = r
	}
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"invalid_json", http.StatusBadRequest},
		{"invalid_body", http.StatusBadRequest},
		{"model_not_found", http.StatusNotFound},
		{"payment_required", http.StatusPaymentRequired},
	} {
		r, ok := byCode[tc.code]
		if !ok || r.Status != tc.status || r.Attempts != 0 || r.RequestID == "" || r.TS == "" {
			t.Fatalf("recent %s = %+v", tc.code, r)
		}
	}
	logs := logBuf.String()
	for _, code := range []string{"invalid_json", "invalid_body", "model_not_found", "payment_required"} {
		if !strings.Contains(logs, `"error_code":"`+code+`"`) {
			t.Fatalf("logs missing preflight code %s:\n%s", code, logs)
		}
	}
	if !strings.Contains(logs, `"request_id"`) {
		t.Fatalf("logs missing request_id:\n%s", logs)
	}
	if stats.Aliases["a/one"].Requests != 0 {
		t.Fatalf("unexpected pool requests recorded: %+v", stats.Aliases["a/one"])
	}
}

func TestPreflightAllCoolingAndExhaustedLogging(t *testing.T) {
	var calls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer upstream.Close()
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
  a/two:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, upstream.URL, upstream.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/two","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "free_pool_exhausted") || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("exhausted: %d retry=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	stats := getStats(t, ts.URL)
	first := stats.RecentRequests[0]
	if first.ErrorCode != "free_pool_exhausted" || first.Status != http.StatusTooManyRequests || first.Attempts != 2 || first.Provider != "" {
		t.Fatalf("exhausted recent = %+v", first)
	}
	if stats.Aliases["a/two"].RateLimits != 1 || stats.Aliases["a/two"].Errors != 1 {
		t.Fatalf("alias counters = %+v", stats.Aliases["a/two"])
	}
	resp, body = doChat(t, ts.URL, `{"model":"a/two","messages":[{"role":"user","content":"again"}]}`, nil)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "free_pool_exhausted") || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("all cooling: %d retry=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if calls != 2 {
		t.Fatalf("all-cooling short-circuit called upstream %d times", calls)
	}
	stats = getStats(t, ts.URL)
	second := stats.RecentRequests[0]
	if second.ErrorCode != "free_pool_exhausted" || second.Attempts != 0 || second.Status != http.StatusTooManyRequests {
		t.Fatalf("all-cooling recent = %+v", second)
	}
	if !strings.Contains(logBuf.String(), `"error_code":"free_pool_exhausted"`) {
		t.Fatalf("logs missing free_pool_exhausted:\n%s", logBuf.String())
	}
}

func TestPreflightNoCandidatesWithHealthDisabled(t *testing.T) {
	disabled := false
	dir := t.TempDir()
	cfg := &config.Config{
		Server: config.ServerConfig{FirstTokenTimeoutSec: 2, FailoverDeadlineSec: 45},
		BudgetGuard: config.BudgetGuardConfig{
			Currency: "RUB", StoragePath: filepath.Join(dir, "usage.json"),
			OnLimitExceeded:        config.LimitExceededConfig{HTTPStatus: 402, ErrorType: "budget_exceeded", Message: "budget exceeded"},
			AssumedMaxOutputTokens: 100,
		},
		PoolHealth: config.PoolHealthConfig{Enabled: &disabled},
		Providers:  map[string]*config.Provider{},
		Aliases: map[string]*config.Alias{
			"a/empty": {Type: "pool", Strategy: "round_robin", Pool: []config.PoolEntry{}},
		},
	}
	guard, err := budget.New(budget.Options{StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	srv := New(cfg, guard, slog.New(slog.NewJSONHandler(&buf, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/empty","messages":[]}`, nil)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "no_candidates") {
		t.Fatalf("no candidates: %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(buf.String(), `"error_code":"no_candidates"`) {
		t.Fatalf("logs missing no_candidates:\n%s", buf.String())
	}
}
