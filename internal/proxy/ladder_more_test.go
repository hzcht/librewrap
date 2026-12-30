package proxy

import (
	"encoding/json"
	"fmt"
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

func ladderTestYAML(freeURL, cheapURL, freeModelExtra, ladderExtra, tiers string, cheapDaily float64) string {
	return fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 2
  stream_idle_timeout_sec: 1
budget_guard:
  currency: RUB
  budgets:
    cheap:
      daily_limit: %g
      monthly_limit: 100
      hard_stop: true
providers:
  free:
    base_url: %q
    api_key: "${FREE_KEY}"
    models:
      m:
        upstream_name: m
%v  cheap:
    base_url: %q
    api_key: "${CHEAP_KEY}"
    models:
      flash:
        upstream_name: flash
        cost_per_1m_input: 100
        cost_per_1m_output: 200
        max_output_tokens: 1000
        context_window: 1000000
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
    reserve_max_output_tokens: 1000
    pool:
      - {provider: cheap, model: flash, priority: 1}
  librewrap/auto:
    type: ladder
    tiers: %s
%v    sticky:
      enabled: true
      header: "X-Session-ID"
      fallback_to_client_hash: true
`, cheapDaily, freeURL, freeModelExtra, cheapURL, tiers, ladderExtra)
}

func startLadderProxy(t *testing.T, freeURL, cheapURL, freeModelExtra, ladderExtra, tiers string) (*httptest.Server, *budget.Guard) {
	t.Helper()
	cfg, err := config.Parse([]byte(ladderTestYAML(freeURL, cheapURL, freeModelExtra, ladderExtra, tiers, 10)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB",
		Budgets: cfg.BudgetGuard.BudgetConfigs(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, guard, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, guard
}

func okJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
}

func rateLimitedJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
}

func TestLadderBudgetExhaustedStopsWith402(t *testing.T) {
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	var cheapHits atomic.Int32
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rateLimitedJSON(w)
	}))
	defer free.Close()
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		okJSON(w)
	}))
	defer cheap.Close()
	cfg, err := config.Parse([]byte(ladderTestYAML(free.URL, cheap.URL, "", "", `["librewrap/free", "librewrap/cheap"]`, 0.000001)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB",
		Budgets: cfg.BudgetGuard.BudgetConfigs(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(cfg, guard, nil).Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/auto","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Session-ID": "s1"})
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	var apiErr struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &apiErr); err != nil {
		t.Fatalf("response must be a single JSON error: %v body=%q", err, body)
	}
	if apiErr.Error.Code != "budget_exhausted" {
		t.Fatalf("error code=%q body=%s", apiErr.Error.Code, body)
	}
	if cheapHits.Load() != 0 {
		t.Fatalf("paid tier must not be called after budget denial: hits=%d", cheapHits.Load())
	}
	if resp.Header.Get("X-Librewrap-Tier") != "cheap" {
		t.Fatalf("tier header=%q", resp.Header.Get("X-Librewrap-Tier"))
	}
	st, _ := guard.NamedStatus("cheap")
	if st.SpentToday != 0 || st.Reserved != 0 {
		t.Fatalf("budget mutated after denial: %+v", st)
	}
	for name, bs := range guard.NamedStatuses() {
		if bs.Reserved != 0 {
			t.Fatalf("reservation leaked on budget %s: %+v", name, bs)
		}
	}
}

func TestLadderRespectsEscalateOnAndMinReserve(t *testing.T) {
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	for _, tc := range []struct {
		name        string
		ladderExtra string
	}{
		{name: "escalate_on_restricts_reason", ladderExtra: "    escalate_on: [\"context_gap\"]\n"},
		{name: "min_reserve_blocks_escalation", ladderExtra: "    escalation_min_reserve_sec: 999\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cheapHits atomic.Int32
			free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				rateLimitedJSON(w)
			}))
			defer free.Close()
			cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				cheapHits.Add(1)
				okJSON(w)
			}))
			defer cheap.Close()
			ts, _ := startLadderProxy(t, free.URL, cheap.URL, "", tc.ladderExtra, `["librewrap/free", "librewrap/cheap"]`)
			resp, body := doChat(t, ts.URL, `{"model":"librewrap/auto","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Session-ID": "s1"})
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if !strings.Contains(string(body), `"free_pool_exhausted"`) {
				t.Fatalf("body=%s", body)
			}
			if cheapHits.Load() != 0 {
				t.Fatalf("cheap hits=%d, want 0", cheapHits.Load())
			}
			if resp.Header.Get("X-Librewrap-Escalated") != "" {
				t.Fatalf("unexpected escalation header: %q", resp.Header.Get("X-Librewrap-Escalated"))
			}
		})
	}
}

func TestLadderEscalatesOnCapabilityGap(t *testing.T) {
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	var freeHits, cheapHits atomic.Int32
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		freeHits.Add(1)
		okJSON(w)
	}))
	defer free.Close()
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		okJSON(w)
	}))
	defer cheap.Close()
	ts, _ := startLadderProxy(t, free.URL, cheap.URL, "        supports_tools: false\n", "", `["librewrap/free", "librewrap/cheap"]`)
	req := `{"model":"librewrap/auto","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`
	resp, body := doChat(t, ts.URL, req, map[string]string{"X-Session-ID": "s1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Librewrap-Tier") != "cheap" ||
		resp.Header.Get("X-Librewrap-Escalated") != "true" ||
		resp.Header.Get("X-Librewrap-Escalation-Reason") != "capability_gap" {
		t.Fatalf("headers tier=%q escalated=%q reason=%q",
			resp.Header.Get("X-Librewrap-Tier"), resp.Header.Get("X-Librewrap-Escalated"), resp.Header.Get("X-Librewrap-Escalation-Reason"))
	}
	if freeHits.Load() != 0 || cheapHits.Load() != 1 {
		t.Fatalf("hits free=%d cheap=%d", freeHits.Load(), cheapHits.Load())
	}
}

func TestLadderEscalatesOnContextGap(t *testing.T) {
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	var freeHits, cheapHits atomic.Int32
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		freeHits.Add(1)
		okJSON(w)
	}))
	defer free.Close()
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cheapHits.Add(1)
		okJSON(w)
	}))
	defer cheap.Close()
	ts, _ := startLadderProxy(t, free.URL, cheap.URL, "        context_window: 100\n", "", `["librewrap/free", "librewrap/cheap"]`)
	req := fmt.Sprintf(`{"model":"librewrap/auto","messages":[{"role":"user","content":%q}]}`, strings.Repeat("a", 1000))
	resp, body := doChat(t, ts.URL, req, map[string]string{"X-Session-ID": "s1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Librewrap-Tier") != "cheap" ||
		resp.Header.Get("X-Librewrap-Escalated") != "true" ||
		resp.Header.Get("X-Librewrap-Escalation-Reason") != "context_gap" {
		t.Fatalf("headers tier=%q escalated=%q reason=%q",
			resp.Header.Get("X-Librewrap-Tier"), resp.Header.Get("X-Librewrap-Escalated"), resp.Header.Get("X-Librewrap-Escalation-Reason"))
	}
	if freeHits.Load() != 0 || cheapHits.Load() != 1 {
		t.Fatalf("hits free=%d cheap=%d", freeHits.Load(), cheapHits.Load())
	}
}

func TestLadderNoEscalationAfterFirstByteReleasesBudget(t *testing.T) {
	t.Setenv("FREE_KEY", "free-key")
	t.Setenv("CHEAP_KEY", "cheap-key")
	var freeHits, cheapHits atomic.Int32
	cheap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cheapHits.Add(1)
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer cheap.Close()
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		freeHits.Add(1)
		okJSON(w)
	}))
	defer free.Close()
	// Paid tier first so a stream break exercises reservation release and the
	// no-escalation-after-first-byte rule.
	ts, guard := startLadderProxy(t, free.URL, cheap.URL, "", "", `["librewrap/cheap", "librewrap/free"]`)
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Session-ID": "s1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Librewrap-Provider") != "cheap" {
		t.Fatalf("provider=%q body=%s", resp.Header.Get("X-Librewrap-Provider"), body)
	}
	if freeHits.Load() != 0 || cheapHits.Load() != 1 {
		t.Fatalf("hits free=%d cheap=%d", freeHits.Load(), cheapHits.Load())
	}
	st, _ := guard.NamedStatus("cheap")
	if st.Reserved != 0 {
		t.Fatalf("reserved budget leaked after stream break: %+v", st)
	}
	for name, bs := range guard.NamedStatuses() {
		if bs.Reserved != 0 {
			t.Fatalf("reservation leaked on budget %s: %+v", name, bs)
		}
	}
}
