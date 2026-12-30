package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

func TestLadderEscalatesFromFreeToCheapAndReservesBudget(t *testing.T) {
	var cheapHits int32
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer free.Close()
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&cheapHits, 1)
		if !strings.Contains(r.Header.Get("Authorization"), "cheap-key") {
			t.Errorf("missing cheap auth")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.001}}`))
	}))
	defer cheap.Close()
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	yml := fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 2
budget_guard:
  currency: RUB
  budgets:
    cheap:
      daily_limit: 10
      monthly_limit: 100
      hard_stop: true
providers:
  free:
    base_url: %q
    api_key: "${FREE_KEY}"
    models:
      m:
        upstream_name: m
  cheap:
    base_url: %q
    api_key: "${CHEAP_KEY}"
    models:
      flash:
        upstream_name: flash
        cost_per_1m_input: 100
        cost_per_1m_output: 200
        max_output_tokens: 1000
aliases:
  librewrap/free:
    type: pool
    strategy: priority
    pool:
      - {provider: free, model: m, priority: 1}
  librewrap/cheap:
    type: pool
    strategy: priority
    budget: cheap
    budget_guard_enforced: true
    pool:
      - {provider: cheap, model: flash, priority: 1}
  librewrap/auto:
    type: ladder
    tiers: ["librewrap/free", "librewrap/cheap"]
    restick_after_escalation: true
    sticky:
      enabled: true
      header: "X-Session-ID"
      fallback_to_client_hash: true
`, free.URL, cheap.URL)
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB", Budgets: cfg.BudgetGuard.BudgetConfigs()})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, guard, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/auto","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Session-ID": "s1"})
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Librewrap-Tier") != "cheap" || resp.Header.Get("X-Librewrap-Escalated") != "true" ||
		resp.Header.Get("X-Librewrap-Escalation-Reason") != "candidates_exhausted" {
		t.Fatalf("headers tier=%q escalated=%q reason=%q", resp.Header.Get("X-Librewrap-Tier"), resp.Header.Get("X-Librewrap-Escalated"), resp.Header.Get("X-Librewrap-Escalation-Reason"))
	}
	if resp.Header.Get("X-Librewrap-Budget-Remaining") == "" {
		t.Fatal("missing X-Librewrap-Budget-Remaining on named-budget paid tier")
	}
	if atomic.LoadInt32(&cheapHits) != 1 {
		t.Fatalf("cheap hits=%d", cheapHits)
	}
	st, _ := guard.NamedStatus("cheap")
	if st.SpentToday <= 0 || st.Reserved != 0 {
		t.Fatalf("budget status=%+v", st)
	}
	stats := getStats(t, ts.URL)
	nb, ok := stats.NamedBudgets["cheap"]
	if !ok || nb.SpentToday <= 0 || nb.DailyLimit <= 0 {
		t.Fatalf("/stats named_budgets = %+v", stats.NamedBudgets)
	}
	for _, cd := range stats.Cooldowns {
		if cd.Provider == "cheap" && cd.Model == "flash" {
			t.Fatalf("paid pool candidate cooled after expected usage.cost: %+v", cd)
		}
	}
	if stats.UnexpectedCost.Count != 0 {
		t.Fatalf("paid pool usage.cost misclassified as unexpected: %+v", stats.UnexpectedCost)
	}
}
