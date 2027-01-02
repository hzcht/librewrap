package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestBudgetDeniedResponseHasRetryAfterAndResetDetails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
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
  a/paid:
    type: direct
    provider: premium
    model: exp
    budget: premium
    budget_guard_enforced: true
`, upstream.URL)
	srv, _ := newPolicyProxy(t, yml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/paid","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" || resp.Header.Get("X-Librewrap-Next-Reset") == "" {
		t.Fatalf("missing reset headers: retry-after=%q next-reset=%q", resp.Header.Get("Retry-After"), resp.Header.Get("X-Librewrap-Next-Reset"))
	}
	if sec, err := strconv.Atoi(resp.Header.Get("Retry-After")); err != nil || sec <= 0 {
		t.Fatalf("Retry-After = %q (err %v)", resp.Header.Get("Retry-After"), err)
	}
	for _, want := range []string{"budget_exhausted", "daily", "monthly", "resets at"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("body missing %q: %s", want, body)
		}
	}
	stats := getStats(t, ts.URL)
	if stats.PolicyBlockedTotal != 1 || stats.Aliases["a/paid"].PolicyBlocked != 1 {
		t.Fatalf("policy blocked counters: total=%d alias=%+v", stats.PolicyBlockedTotal, stats.Aliases["a/paid"])
	}
}

func TestStatsPolicyBlockedAndCancelledCost(t *testing.T) {
	stats := newStatsTracker(&config.Config{}, time.Now())
	stats.recordRequestDetail("a/paid", 0, false, http.StatusPaymentRequired, "budget_exhausted", 0, 0, 0, 0, 0)
	stats.recordCancelledCost("a/paid", "p", 0.5)
	extras := stats.snapshotExtras()
	if extras.PolicyBlockedTotal != 1 || extras.CancelledCostTotal != 0.5 {
		t.Fatalf("extras = %+v", extras)
	}
	aliases, providers, _, _, _, _, _, _ := stats.snapshot()
	if aliases["a/paid"].PolicyBlocked != 1 || aliases["a/paid"].CancelledCost != 0.5 {
		t.Fatalf("alias counters = %+v", aliases["a/paid"])
	}
	if providers["p"].CancelledCost != 0.5 {
		t.Fatalf("provider counters = %+v", providers["p"])
	}
}
