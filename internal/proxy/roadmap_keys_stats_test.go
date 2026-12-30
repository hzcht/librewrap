package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestStatsTrackerRingAndMethods(t *testing.T) {
	cfg := &config.Config{
		Aliases:   map[string]*config.Alias{"a": {}},
		Providers: map[string]*config.Provider{"p": {}},
	}
	started := time.Now().Add(-5 * time.Second)
	tracker := newStatsTracker(cfg, started)
	for i := 0; i < recentRequestLimit+10; i++ {
		tracker.recordRecent(recentRequest{RequestID: strconv.Itoa(i)})
	}
	tracker.recordRequestDetail("a", 2, false, http.StatusTooManyRequests, "free_pool_exhausted", 0, 0, 0, 15, 0)
	tracker.recordRequestDetail("a", 1, true, 0, "", 10, 4, 0.25, 20, 1)
	tracker.recordBadToolJSON("a", "p", 0)
	tracker.recordBadToolJSON("a", "p", 2)
	tracker.recordProviderUsage("", 1, 1, 1)
	tracker.recordProviderUsage("p", 10, 4, 0.25)
	tracker.recordProviderTTFT("", 10)
	tracker.recordProviderTTFT("p", 0)
	tracker.recordProviderTTFT("p", 25)
	tracker.recordUnexpectedCost("a", "p", 0.5)
	tracker.recordQuotaExhausted("p")
	tracker.recordAttempt("p", true)
	tracker.recordAttempt("p", false)
	tracker.recordRequestDetail("lazy", 0, true, 0, "", 1, 1, 0, 0, 0)

	aliases, providers, recent, unexpected, badTool, quota, uptime, _ := tracker.snapshot()
	if len(recent) != recentRequestLimit || recent[0].RequestID != strconv.Itoa(recentRequestLimit+9) || recent[len(recent)-1].RequestID != "10" {
		t.Fatalf("recent ring head=%+v tail=%+v len=%d", recent[0], recent[len(recent)-1], len(recent))
	}
	if uptime < 4 {
		t.Fatalf("uptime = %d", uptime)
	}
	a := aliases["a"]
	if a.Requests != 2 || a.Errors != 1 || a.Attempts != 3 || a.RateLimits != 1 || a.TTFTSumMS != 35 || a.TTFTCount != 2 {
		t.Fatalf("alias counters = %+v", a)
	}
	if a.PromptTokens != 10 || a.CompletionTokens != 4 || a.Cost != 0.25 || a.BadToolJSON != 3 || a.UnexpectedCost != 1 {
		t.Fatalf("alias counters usage = %+v", a)
	}
	if badTool != 3 || quota != 1 || unexpected.Count != 1 || unexpected.TotalValue != 0.5 {
		t.Fatalf("totals bad=%d quota=%d unexpected=%+v", badTool, quota, unexpected)
	}
	p := providers["p"]
	if p.Attempts != 2 || p.Requests != 1 || p.Errors != 1 || p.PromptTokens != 10 || p.BadToolJSON != 2 || p.QuotaExhausted != 1 || p.UnexpectedCost != 1 || p.TTFTSumMS != 25 || p.TTFTCount != 1 {
		t.Fatalf("provider counters = %+v", p)
	}
	if aliases["lazy"].Requests != 1 || providers["lazy"].Requests != 0 {
		t.Fatalf("lazy alias = %+v provider = %+v", aliases["lazy"], providers["lazy"])
	}
	// Zero counters stay comparable.
	if (counters{}) != (counters{}) {
		t.Fatal("counters must be comparable")
	}
}

func multiKeyYAML(url string) string {
	return fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: %q
    api_keys: ["${MULTI_K1}", "${MULTI_K2}"]
    models:
      m: {upstream_name: "m-up", cost_per_1m_input: 0, cost_per_1m_output: 0}
aliases:
  a/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, url)
}

func TestMultiKeyRetriesOtherKeyAndCoolsKey(t *testing.T) {
	t.Setenv("MULTI_K1", "key-one")
	t.Setenv("MULTI_K2", "key-two")
	var key1Calls, key2Calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer key-one":
			key1Calls.Add(1)
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case "Bearer key-two":
			key2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
		default:
			t.Errorf("unexpected Authorization header")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()
	srv, _, _ := newFlowProxy(t, multiKeyYAML(upstream.URL))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if key1Calls.Load() != 1 || key2Calls.Load() != 1 {
		t.Fatalf("key calls k1=%d k2=%d", key1Calls.Load(), key2Calls.Load())
	}
	stats := getStats(t, ts.URL)
	keyInfo, ok := stats.ProviderKeys["p"]
	if !ok || keyInfo.Total != 2 || keyInfo.Cooling != 1 {
		t.Fatalf("provider_keys = %+v", stats.ProviderKeys)
	}
	if len(stats.Cooldowns) != 0 {
		t.Fatalf("key-level 429 must not cool the model candidate: %+v", stats.Cooldowns)
	}
	if stats.Providers["p"].Requests != 1 || stats.Providers["p"].Errors != 1 {
		t.Fatalf("provider counters = %+v", stats.Providers["p"])
	}
	resp, _ = doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"next"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("second: status=%d attempts=%q", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"))
	}
	if key1Calls.Load() != 1 || key2Calls.Load() != 2 {
		t.Fatalf("second key calls k1=%d k2=%d", key1Calls.Load(), key2Calls.Load())
	}
}

func TestMultiKey401AndAllKeysCooling(t *testing.T) {
	t.Setenv("MULTI_K1", "key-one")
	t.Setenv("MULTI_K2", "key-two")
	t.Run("401 rotates key", func(t *testing.T) {
		var key2Calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer key-one" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
				return
			}
			key2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		}))
		defer upstream.Close()
		srv, _, _ := newFlowProxy(t, multiKeyYAML(upstream.URL))
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		resp, body := doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "2" || key2Calls.Load() != 1 {
			t.Fatalf("401 rotate: status=%d attempts=%q k2=%d body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), key2Calls.Load(), body)
		}
	})
	t.Run("all keys cooling", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		}))
		defer upstream.Close()
		srv, _, _ := newFlowProxy(t, multiKeyYAML(upstream.URL))
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		resp, body := doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "free_pool_exhausted") || resp.Header.Get("X-Librewrap-Attempts") != "2" {
			t.Fatalf("first: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
		}
		resp, body = doChat(t, ts.URL, `{"model":"a/free","messages":[{"role":"user","content":"again"}]}`, nil)
		if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "free_pool_exhausted") || resp.Header.Get("X-Librewrap-Attempts") != "0" {
			t.Fatalf("second: status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
		}
		if calls.Load() != 2 {
			t.Fatalf("all-cooling keys must short-circuit upstream, calls=%d", calls.Load())
		}
		stats := getStats(t, ts.URL)
		if stats.ProviderKeys["p"].Cooling != 2 || stats.RecentRequests[0].Attempts != 0 || stats.RecentRequests[0].Status != http.StatusTooManyRequests {
			t.Fatalf("stats keys=%+v recent=%+v", stats.ProviderKeys, stats.RecentRequests[0])
		}
	})
}

func TestKeyPoolHelpers(t *testing.T) {
	t.Setenv("MULTI_K1", "key-one")
	t.Setenv("MULTI_K2", "key-two")
	t.Setenv("FLOW_Q_KEY", "q-key")
	srv, _, _ := newFlowProxy(t, `
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_keys: ["${MULTI_K1}", "${MULTI_K2}"]
    models:
      m: {upstream_name: "m-up"}
  q:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_Q_KEY}"
    models:
      mq: {upstream_name: "mq"}
aliases:
  a/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`)
	if idx, key, ok := srv.pickKey("p", nil); ok || idx != -1 || key != "" {
		t.Fatalf("pickKey empty = %d %q %v", idx, key, ok)
	}
	keys := srv.currentCfg().Providers["p"].EffectiveAPIKeys()
	if len(keys) != 2 {
		t.Fatalf("effective keys = %d", len(keys))
	}
	firstIdx, firstKey, ok := srv.pickKey("p", keys)
	if !ok || firstIdx != 0 || firstKey != "key-one" {
		t.Fatalf("first pick = %d %q %v", firstIdx, firstKey, ok)
	}
	secondIdx, secondKey, ok := srv.pickKey("p", keys)
	if !ok || secondIdx != 1 || secondKey != "key-two" {
		t.Fatalf("second pick = %d %q %v", secondIdx, secondKey, ok)
	}
	if thirdIdx, _, _ := srv.pickKey("p", keys); thirdIdx != 0 {
		t.Fatalf("round robin third pick = %d", thirdIdx)
	}
	srv.coolKey("p", 0, time.Minute)
	if idx, key, ok := srv.pickKey("p", keys); !ok || idx != 1 || key != "key-two" {
		t.Fatalf("pick after cooling key0 = %d %q %v", idx, key, ok)
	}
	if got := srv.healthyKeyCount("p", 2); got != 1 {
		t.Fatalf("healthyKeyCount = %d", got)
	}
	if got := srv.healthyKeyCount("q", 1); got != 1 {
		t.Fatalf("healthyKeyCount single = %d", got)
	}
	if got := srv.healthyKeyCount("p", 0); got != 0 {
		t.Fatalf("healthyKeyCount zero = %d", got)
	}
	srv.coolKey("p", 1, time.Minute)
	if _, _, ok := srv.pickKey("p", keys); ok {
		t.Fatal("all cooling keys must fail pickKey")
	}
	snap := srv.keyPoolSnapshot(srv.currentCfg())
	if snap["p"].Total != 2 || snap["p"].Cooling != 2 || snap["q"].Total != 1 || snap["q"].Cooling != 0 {
		t.Fatalf("keyPoolSnapshot = %+v", snap)
	}
	nilSnap := srv.keyPoolSnapshot(&config.Config{Providers: map[string]*config.Provider{"nil": nil, "empty": {}}})
	if len(nilSnap) != 0 {
		t.Fatalf("nil providers snapshot = %+v", nilSnap)
	}
	if keySlot("p", 3) != "p#3" {
		t.Fatalf("keySlot = %q", keySlot("p", 3))
	}
	srv.noteProvider429("p")
	cands := []candidate{{provider: "p", model: "m1"}, {provider: "p", model: "m2"}, {provider: "q", model: "mq"}}
	noKeep := srv.deprioritizeRecent429(append([]candidate{}, cands...), false)
	if noKeep[0].provider != "q" || noKeep[1].provider != "p" {
		t.Fatalf("deprioritize noKeep = %+v", noKeep)
	}
	keep := srv.deprioritizeRecent429(append([]candidate{}, cands...), true)
	if keep[0].provider != "p" || keep[1].provider != "q" || keep[2].provider != "p" {
		t.Fatalf("deprioritize keepFirst = %+v", keep)
	}
}

func TestRunCandidateMaxInFlightQueueWaitAndTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	srv, _, logBuf := newFlowProxy(t, fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    max_in_flight: 1
    models:
      m: {upstream_name: "m-up"}
aliases:
  a:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, upstream.URL))
	st := srv.currentState()
	prov := st.cfg.Providers["p"]
	mdl := prov.Models["m"]
	req := map[string]any{"model": "a", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	meta := responseMeta{chosen: candidate{provider: "p", model: "m"}, attempts: 1, startedAt: time.Now()}
	sem := st.provSem["p"]
	if sem == nil || cap(sem) != 1 {
		t.Fatalf("semaphore not built: %#v", sem)
	}
	sem <- struct{}{}
	out := srv.runCandidate(st, context.Background(), httptest.NewRecorder(), prov, "k", mdl, req, false, meta, 10*time.Millisecond)
	if out.kind != outcomeRetryable || out.err == nil || !strings.Contains(out.err.Error(), "queue wait exceeded failover deadline") {
		t.Fatalf("queue timeout outcome = %+v", out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out = srv.runCandidate(st, ctx, httptest.NewRecorder(), prov, "k", mdl, req, false, meta, time.Second)
	if out.kind != outcomeRetryable || out.err == nil || !strings.Contains(out.err.Error(), "context canceled") {
		t.Fatalf("context canceled outcome = %+v", out)
	}
	go func() {
		time.Sleep(25 * time.Millisecond)
		<-sem
	}()
	rec := httptest.NewRecorder()
	out = srv.runCandidate(st, context.Background(), rec, prov, "k", mdl, req, false, meta, time.Second)
	if out.kind != outcomeSuccess || out.status != http.StatusOK {
		t.Fatalf("queued success outcome = %+v", out)
	}
	if !strings.Contains(logBuf.String(), "provider queue wait") || !strings.Contains(logBuf.String(), "queued_wait_ms") {
		t.Fatalf("log missing provider queue wait:\n%s", logBuf.String())
	}
	if len(sem) != 0 {
		t.Fatalf("semaphore not released: len=%d", len(sem))
	}
	if !strings.Contains(rec.Body.String(), `"content":"ok"`) {
		t.Fatalf("response body = %s", rec.Body.String())
	}
}
