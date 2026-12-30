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

func TestMetricsEndpointExposesCountersBudgetsAndCooldowns(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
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
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, guard, _ := newFlowProxy(t, yaml)
	guard.SetBudgets(map[string]budget.BudgetConfig{
		"cheap": {DailyLimit: 10, MonthlyLimit: 100, DayBoundary: "utc", HardStop: true},
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"secret prompt"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("chat status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}

	res, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("/metrics status=%d content-type=%q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	for _, want := range []string{
		`librewrap_build_info{version="`,
		"librewrap_uptime_seconds ",
		`librewrap_alias_requests_total{alias="a/one"} 1`,
		`librewrap_alias_prompt_tokens_total{alias="a/one"} 5`,
		`librewrap_provider_requests_total{provider="p2"} 1`,
		`librewrap_provider_completion_tokens_total{provider="p2"} 2`,
		`librewrap_provider_keys_total{provider="p2"} 1`,
		`librewrap_cooldown_active{provider="p1",model="m1",reason="`,
		`librewrap_cooldown_retry_after_seconds{provider="p1",model="m1"}`,
		`librewrap_budget_daily_limit{currency="RUB"} 100`,
		`librewrap_named_budget_daily_limit{budget="cheap",currency="RUB"} 10`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret prompt") || strings.Contains(text, "flow-key") {
		t.Fatalf("/metrics leaked request/secret data:\n%s", text)
	}
}

func TestMetricsRequiresLoopbackWithoutAPIKey(t *testing.T) {
	srv, _, _ := newFlowProxy(t, `
version: "1"
budget_guard: {currency: RUB}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a/one:
    type: pool
    pool: [{provider: p, model: m}]
`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.10:4321"
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote /metrics status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "/metrics requires loopback") {
		t.Fatalf("remote /metrics body=%s", rec.Body.String())
	}
}

func TestPrometheusLabelEscaping(t *testing.T) {
	got := labelSet("a", "line1\nline2", "quote", `x"y`, "slash", `c:\tmp`)
	want := `a="line1\nline2",quote="x\"y",slash="c:\\tmp"`
	if got != want {
		t.Fatalf("labelSet = %q, want %q", got, want)
	}
}
