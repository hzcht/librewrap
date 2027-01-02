package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWaitForFirstSSEAcceptsReasoningHeartbeats(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	resp := &http.Response{Body: pr}
	const timeout = 150 * time.Millisecond
	go func() {
		for i := 0; i < 4; i++ {
			time.Sleep(60 * time.Millisecond)
			_, _ = io.WriteString(pw, `data: {"choices":[{"delta":{"reasoning_content":"thinking"}}]}`+"\n\n")
		}
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(pw, `data: {"choices":[{"delta":{"content":"answer"}}]}`+"\n\n")
		_ = pw.Close()
	}()
	start := time.Now()
	fr, err := waitForFirstSSE(context.Background(), resp, bufio.NewReader(pr), timeout)
	if err != nil {
		t.Fatalf("waitForFirstSSE: %v", err)
	}
	if elapsed := time.Since(start); elapsed <= timeout {
		t.Fatalf("elapsed %v did not exceed timeout %v; test did not exercise reset", elapsed, timeout)
	}
	if !strings.Contains(string(fr.line), `"answer"`) {
		t.Fatalf("first token line = %s", fr.line)
	}
	if !strings.Contains(string(fr.pre), `"reasoning_content"`) {
		t.Fatalf("reasoning pre-lines = %s", fr.pre)
	}
}

func TestP2CStrategyPrefersBetterTTFT(t *testing.T) {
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
    strategy: p2c
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m, priority: 1}
      - {provider: p2, model: m, priority: 1}
`
	srv, _, _ := newFlowProxy(t, yml)
	cfg := srv.currentCfg()
	srv.stats.recordAttempt("p1", true)
	srv.stats.recordAttempt("p2", true)
	srv.stats.recordProviderTTFT("p1", 100)
	srv.stats.recordProviderTTFT("p2", 500)
	cands, _, _ := srv.selectCandidatesFiltered(srv.currentState(), "a/one", cfg.Aliases["a/one"], "", nil, routeFilter{})
	if len(cands) != 2 || cands[0].provider != "p1" {
		t.Fatalf("p2c order = %+v, want p1 first", cands)
	}
	if !p2cBetter(p2cProviderStats{attempts: 1, success: 1}, p2cProviderStats{attempts: 1, success: 0}) {
		t.Fatal("p2c must prefer higher success ratio")
	}
	if !p2cBetter(p2cProviderStats{attempts: 1, success: 1}, p2cProviderStats{}) {
		t.Fatal("p2c must prefer a measured provider over an unmeasured one")
	}
}

func TestHeadroomStrategyPrefersHigherRemainingQuota(t *testing.T) {
	yml := `
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 10
    models:
      m: {upstream_name: m}
  p2:
    base_url: "http://127.0.0.1:1/v1"
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 10
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: headroom
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m}
      - {provider: p2, model: m}
`
	srv, _, _ := newFlowProxy(t, yml)
	cfg := srv.currentCfg()
	now := srv.now()
	for i := 0; i < 9; i++ {
		if ok, _ := srv.takeProviderQuota("p1", cfg.Providers["p1"], now); !ok {
			t.Fatalf("takeProviderQuota p1 iteration %d denied", i)
		}
	}
	cands, _, _ := srv.selectCandidatesFiltered(srv.currentState(), "a/one", cfg.Aliases["a/one"], "", nil, routeFilter{})
	if len(cands) != 2 || cands[0].provider != "p2" {
		t.Fatalf("headroom order = %+v, want p2 first", cands)
	}
}

func TestQuotaNoResetCanaryBackoff(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealth(time.Second, 5*time.Second)
	h.quotaMax = 40 * time.Second
	h.now = func() time.Time { return now }
	c := candidate{provider: "p", model: "m"}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 40 * time.Second}
	for i, w := range want {
		h.failQuota(c, http.StatusTooManyRequests, 0)
		if got := h.entries[healthKey(c)].until.Sub(now); got != w {
			t.Fatalf("canary backoff step %d = %v, want %v", i, got, w)
		}
	}
}

func TestRendezvousStickyIsStatelessAcrossRestart(t *testing.T) {
	okBody := `{"choices":[{"message":{"content":"ok"}}]}`
	p1 := newProviderServer(t, 0, okBody, false)
	p2 := newProviderServer(t, 0, okBody, false)
	yml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
pool_health: {enabled: false}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky:
      enabled: true
      mode: rendezvous
      header: "X-Session-ID"
      fallback_to_client_hash: false
      ttl_sec: 3600
    pool:
      - {provider: p1, model: m, priority: 1}
      - {provider: p2, model: m, priority: 2}
`, p1.srv.URL, p2.srv.URL)
	sessionKey := ""
	for i := 0; i < 100; i++ {
		candidateKey := fmt.Sprintf("session-%d", i)
		if rendezvousScore("h:"+candidateKey, candidate{provider: "p2", model: "m"}) >
			rendezvousScore("h:"+candidateKey, candidate{provider: "p1", model: "m"}) {
			sessionKey = candidateKey
			break
		}
	}
	if sessionKey == "" {
		t.Fatal("could not find a session key preferring p2")
	}
	body := `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`
	headers := map[string]string{"X-Session-ID": sessionKey}

	srv1, _, _ := newFlowProxy(t, yml)
	ts1 := httptest.NewServer(srv1.Handler())
	defer ts1.Close()
	resp, data := doChat(t, ts1.URL, body, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("first process: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), data)
	}
	srv1.stickyMu.Lock()
	stickyEntries := len(srv1.sticky)
	srv1.stickyMu.Unlock()
	if stickyEntries != 0 {
		t.Fatalf("rendezvous mode wrote %d sticky entries", stickyEntries)
	}

	srv2, _, _ := newFlowProxy(t, yml)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	resp, data = doChat(t, ts2.URL, body, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("restarted process: status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), data)
	}
}
