package proxy

import (
	"net/http"
	"testing"
	"time"
)

func TestEstimateInputTokensForMessageFraming(t *testing.T) {
	req := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
			map[string]any{"role": "assistant", "content": "world"},
		},
	}
	const want = (4 + 5 + 4 + 9 + 5 + 4) / 4
	if got := estimateInputTokensFor(req, []byte(`{"model":"x"}`)); got != want {
		t.Fatalf("estimateInputTokensFor = %d, want %d", got, want)
	}
	raw := []byte("1234567890")
	if got := estimateInputTokensFor(map[string]any{}, raw); got != estimateInputTokens(raw) {
		t.Fatalf("fallback estimate = %d, want %d", got, estimateInputTokens(raw))
	}
}

func TestCostStrategyOrdersByInputPriceAndHeadroom(t *testing.T) {
	yml := `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    b: {daily_limit: 1000, monthly_limit: 10000}
providers:
  freeA:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 10
    models:
      m: {upstream_name: m}
  freeB:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 10
    models:
      m: {upstream_name: m}
  cheap:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m, cost_per_1m_input: 1, cost_per_1m_output: 5}
  exp:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m, cost_per_1m_input: 10, cost_per_1m_output: 10}
aliases:
  a:
    type: pool
    strategy: cost
    budget: b
    sticky: {enabled: false}
    pool:
      - {provider: exp, model: m}
      - {provider: cheap, model: m}
      - {provider: freeA, model: m}
      - {provider: freeB, model: m}
`
	srv, _, _ := newFlowProxy(t, yml)
	cfg := srv.currentCfg()
	alias := cfg.Aliases["a"]
	now := srv.now()
	for i := 0; i < 9; i++ {
		ok, _ := srv.takeProviderQuota("freeA", cfg.Providers["freeA"], now)
		if !ok {
			t.Fatalf("takeProviderQuota freeA iteration %d denied", i)
		}
	}
	cands := []candidate{
		{provider: "exp", model: "m"},
		{provider: "cheap", model: "m"},
		{provider: "ghost", model: "m"},
		{provider: "freeA", model: "m"},
		{provider: "freeB", model: "m"},
	}
	srv.sortCost(cands, alias, cfg)
	want := []candidate{
		{provider: "freeB", model: "m"},
		{provider: "freeA", model: "m"},
		{provider: "cheap", model: "m"},
		{provider: "exp", model: "m"},
		{provider: "ghost", model: "m"},
	}
	for i := range want {
		if cands[i] != want[i] {
			t.Fatalf("cost order = %+v, want %+v", cands, want)
		}
	}
}

func TestCandidateHealthClassCooldownsAndJitter(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealthWithOptions(healthOptions{
		Base: 30 * time.Second, Max: 300 * time.Second,
		RateLimit: 15 * time.Second, ServerError: 60 * time.Second, Network: 90 * time.Second,
	})
	h.now = func() time.Time { return now }
	cases := []struct {
		name   string
		cand   candidate
		status int
		class  string
		want   time.Duration
	}{
		{"rate limit", candidate{provider: "p", model: "rl"}, http.StatusTooManyRequests, "rate_limited", 15 * time.Second},
		{"server error", candidate{provider: "p", model: "se"}, http.StatusInternalServerError, "upstream_error", 60 * time.Second},
		{"network timeout", candidate{provider: "p", model: "net"}, 0, "timeout", 90 * time.Second},
		{"gateway timeout", candidate{provider: "p", model: "gw"}, http.StatusGatewayTimeout, "timeout", 90 * time.Second},
	}
	for _, tc := range cases {
		h.failWithClass(tc.cand, tc.status, "", tc.class)
		if got := h.entries[healthKey(tc.cand)].until.Sub(now); got != tc.want {
			t.Fatalf("%s: cooldown = %v, want %v", tc.name, got, tc.want)
		}
	}
	se := candidate{provider: "p", model: "se"}
	h.failWithClass(se, http.StatusInternalServerError, "", "upstream_error")
	if got := h.entries[healthKey(se)].until.Sub(now); got != 120*time.Second {
		t.Fatalf("consecutive 5xx cooldown = %v, want 120s", got)
	}

	h.jitter = 0.5
	h.randFloat = func() float64 { return 0 }
	jc := candidate{provider: "p", model: "jitter"}
	h.failWithClass(jc, http.StatusInternalServerError, "", "upstream_error")
	if got := h.entries[healthKey(jc)].until.Sub(now); got != 30*time.Second {
		t.Fatalf("jittered cooldown = %v, want 30s", got)
	}
	// Retry-After stays exact and is not jittered.
	rc := candidate{provider: "p", model: "retry"}
	h.failWithClass(rc, http.StatusTooManyRequests, "4", "rate_limited")
	if got := h.entries[healthKey(rc)].until.Sub(now); got != 4*time.Second {
		t.Fatalf("Retry-After cooldown = %v, want 4s", got)
	}
}
