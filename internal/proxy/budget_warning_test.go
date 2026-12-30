package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
)

func TestBudgetWarningHeaderAndMetricsGauge(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
  budgets:
    cheap:
      daily_limit: 1.2
      monthly_limit: 100
      hard_stop: true
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m:
        upstream_name: "m"
        cost_per_1m_input: 0
        cost_per_1m_output: 1
aliases:
  a/paid:
    type: direct
    provider: p
    model: m
    budget: "cheap"
    budget_guard_enforced: true
    fallback_policy:
      enabled: false
`, upstream.URL)
	srv, guard, _ := newFlowProxy(t, yaml)
	guard.SetBudgets(map[string]budget.BudgetConfig{
		"cheap": {DailyLimit: 1.2, MonthlyLimit: 100, HardStop: true},
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/paid","max_tokens":1000000,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	warn := resp.Header.Get("X-Librewrap-Budget-Warning")
	if !strings.Contains(warn, "cheap:") || !strings.Contains(warn, "83% used") || !strings.Contains(warn, "RUB remaining") {
		t.Fatalf("budget warning header = %q", warn)
	}

	if ok, err := guard.ReserveNamed("cheap", "seed", 0.96); err != nil || !ok {
		t.Fatalf("seed reserve ok=%v err=%v", ok, err)
	}
	res, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	text := string(raw)
	for _, want := range []string{
		`librewrap_named_budget_warning{budget="cheap",currency="RUB"} 1`,
		`librewrap_named_budget_used_ratio{budget="cheap",currency="RUB"}`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}
}

func TestBudgetWarningUsageHelpers(t *testing.T) {
	status := budget.Status{Currency: "RUB", DailyLimit: 10, SpentToday: 8, Reserved: 1}
	ratio, remaining, limited := budgetStatusUsage(status)
	if !limited || ratio != 0.9 || remaining != 1 {
		t.Fatalf("usage ratio=%v remaining=%v limited=%v", ratio, remaining, limited)
	}
	if r, rem, lim := budgetStatusUsage(budget.Status{}); lim || r != 0 || rem != 0 {
		t.Fatalf("unlimited usage = %v %v %v", r, rem, lim)
	}
	status.MonthlyLimit = 100
	status.SpentMonth = 90
	ratio, remaining, limited = budgetStatusUsage(status)
	if !limited || ratio != 0.91 || remaining != 1 {
		t.Fatalf("tightest usage ratio=%v remaining=%v limited=%v", ratio, remaining, limited)
	}
	if got := budgetHeaderName(""); got != "global" {
		t.Fatalf("global name = %q", got)
	}
	if got := budgetHeaderName("a\nb"); got != "a_b" {
		t.Fatalf("sanitized name = %q", got)
	}
}
