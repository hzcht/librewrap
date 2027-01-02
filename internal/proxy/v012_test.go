package proxy

import (
	"strconv"
	"testing"
	"time"
)

func TestResetAwareStrategyPrefersSoonerQuotaReset(t *testing.T) {
	yml := `
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  p2:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: reset-aware
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m}
      - {provider: p2, model: m}
`
	srv, _, _ := newFlowProxy(t, yml)
	now := time.Now()
	srv.recordRateHint("p1", "10", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
	srv.recordRateHint("p2", "10", strconv.FormatInt(now.Add(time.Minute).Unix(), 10))
	cfg := srv.currentCfg()
	cands, _, _ := srv.selectCandidatesFiltered(srv.currentState(), "a/one", cfg.Aliases["a/one"], "", nil, routeFilter{})
	if len(cands) != 2 || cands[0].provider != "p2" {
		t.Fatalf("reset-aware order = %+v, want p2 first", cands)
	}
}
