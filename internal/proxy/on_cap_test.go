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

func newPolicyProxy(t *testing.T, yml string) (*Server, *budget.Guard) {
	t.Helper()
	t.Setenv("FLOW_KEY", "flow-key")
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
		Budgets:      cfg.BudgetGuard.BudgetConfigs(),
	})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	return New(cfg, guard, slog.New(slog.NewJSONHandler(io.Discard, nil))), guard
}

func TestBudgetOnCapDowngradeRoutesToCheaperAlias(t *testing.T) {
	var premiumHits, cheapHits atomic.Int32
	premiumSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		premiumHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"premium"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer premiumSrv.Close()
	cheapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"cheap"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer cheapSrv.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  budgets:
    premium:
      daily_limit: 0.001
      monthly_limit: 0.001
      hard_stop: true
      on_cap: downgrade
      downgrade_to: librewrap/cheap
providers:
  premium:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      exp:
        upstream_name: exp
        cost_per_1m_input: 1000
        cost_per_1m_output: 1000
  cheap:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      flash:
        upstream_name: flash
aliases:
  librewrap/premium:
    type: direct
    provider: premium
    model: exp
    budget: premium
    budget_guard_enforced: true
    explicit_only: true
  librewrap/cheap:
    type: pool
    strategy: priority
    pool:
      - {provider: cheap, model: flash, priority: 1}
`, premiumSrv.URL, cheapSrv.URL)
	srv, _ := newPolicyProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/premium","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if premiumHits.Load() != 0 || cheapHits.Load() != 1 {
		t.Fatalf("hits premium=%d cheap=%d, want 0/1", premiumHits.Load(), cheapHits.Load())
	}
	if got := resp.Header.Get("X-Librewrap-Downgraded-From"); got != "librewrap/premium" {
		t.Fatalf("downgraded-from = %q", got)
	}
	if got := resp.Header.Get("X-Librewrap-Downgraded-To"); got != "librewrap/cheap" {
		t.Fatalf("downgraded-to = %q", got)
	}
	if got := resp.Header.Get("X-Librewrap-Provider"); got != "cheap" {
		t.Fatalf("provider = %q, want cheap", got)
	}
	if !strings.Contains(string(body), `"cheap"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestBudgetOnCapWarnAllowsRequestWithHeaders(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  budgets:
    premium:
      daily_limit: 0.001
      monthly_limit: 0.001
      hard_stop: true
      on_cap: warn
providers:
  premium:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      exp:
        upstream_name: exp
        cost_per_1m_input: 1000
        cost_per_1m_output: 1000
aliases:
  librewrap/premium:
    type: direct
    provider: premium
    model: exp
    budget: premium
    budget_guard_enforced: true
    explicit_only: true
`, upstream.URL)
	srv, guard := newPolicyProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/premium","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
	if got := resp.Header.Get("X-Warning"); !strings.Contains(got, "cap reached") {
		t.Fatalf("X-Warning = %q", got)
	}
	if got := resp.Header.Get("X-Librewrap-Budget-Warning"); !strings.Contains(got, "100% used") {
		t.Fatalf("X-Librewrap-Budget-Warning = %q", got)
	}
	st, ok := guard.NamedStatus("premium")
	if !ok || st.SpentToday <= st.DailyLimit {
		t.Fatalf("named status = %+v ok=%v (want spend > daily limit)", st, ok)
	}
}

func TestLadderTierBudgetOnCapDowngrade(t *testing.T) {
	var failHits, cheapHits, targetHits atomic.Int32
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		failHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer failSrv.Close()
	cheapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"cheap"}}]}`))
	}))
	defer cheapSrv.Close()
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"target"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer targetSrv.Close()
	yml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  budgets:
    cheap:
      daily_limit: 0.001
      monthly_limit: 0.001
      hard_stop: true
      on_cap: downgrade
      downgrade_to: target
providers:
  fail:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  cheap:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m:
        upstream_name: m
        cost_per_1m_input: 1000
        cost_per_1m_output: 1000
  target:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  free-fail:
    type: pool
    strategy: priority
    pool: [{provider: fail, model: m, priority: 1}]
  cheap:
    type: pool
    strategy: priority
    budget: cheap
    budget_guard_enforced: true
    pool: [{provider: cheap, model: m, priority: 1}]
  target:
    type: pool
    strategy: priority
    pool: [{provider: target, model: m, priority: 1}]
  auto:
    type: ladder
    tiers: [free-fail, cheap]
`, failSrv.URL, cheapSrv.URL, targetSrv.URL)
	srv, _ := newPolicyProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if failHits.Load() != 1 || cheapHits.Load() != 0 || targetHits.Load() != 1 {
		t.Fatalf("hits fail=%d cheap=%d target=%d, want 1/0/1", failHits.Load(), cheapHits.Load(), targetHits.Load())
	}
	if resp.Header.Get("X-Librewrap-Downgraded-From") != "cheap" || resp.Header.Get("X-Librewrap-Downgraded-To") != "target" {
		t.Fatalf("downgrade headers from=%q to=%q", resp.Header.Get("X-Librewrap-Downgraded-From"), resp.Header.Get("X-Librewrap-Downgraded-To"))
	}
	if !strings.Contains(string(body), `"target"`) {
		t.Fatalf("body = %s", body)
	}
}
