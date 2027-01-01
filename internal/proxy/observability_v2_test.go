package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestObservabilityExtrasAndMetrics(t *testing.T) {
	yaml := `
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	srv, _, _ := newFlowProxy(t, yaml)
	srv.stats.recordAttempt("p", true)
	srv.stats.recordStreamBreak("a/one", "p", "upstream_eof")
	srv.stats.recordClientCancel("a/one", "p")
	srv.stats.recordCachedTokens("a/one", "p", 7)
	srv.stats.recordStickySource("header:X-Session-ID")
	srv.stats.recordStickySource("fingerprint")
	if err := srv.Reload(nil); err == nil {
		t.Fatal("nil reload must be rejected")
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	res, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	text := string(raw)
	for _, want := range []string{
		`librewrap_stream_breaks_total{cause="upstream_eof"} 1`,
		`librewrap_stream_breaks_total{cause="idle_timeout"} 0`,
		`librewrap_stream_breaks_total{cause="client_cancel"} 1`,
		`librewrap_stream_breaks_real_total 1`,
		`librewrap_provider_client_cancel_ratio{provider="p"} 1`,
		`librewrap_provider_top1_share 1`,
		`librewrap_sticky_source_total{source="fingerprint"} 1`,
		`librewrap_sticky_source_total{source="header:X-Session-ID"} 1`,
		`librewrap_config_reloads_total{result="rejected"} 1`,
		`librewrap_cached_prompt_tokens_total 7`,
		`librewrap_provider_cached_prompt_tokens_total{provider="p"} 7`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}

	stats := getStats(t, ts.URL)
	if stats.StreamBreaksTotal != 1 || stats.StreamBreaksByCause["upstream_eof"] != 1 || stats.StreamBreaksByCause["client_cancel"] != 1 {
		t.Fatalf("stream break stats = total=%d causes=%+v", stats.StreamBreaksTotal, stats.StreamBreaksByCause)
	}
	if stats.ClientCancelsTotal != 1 || stats.Providers["p"].ClientCancels != 1 || stats.Aliases["a/one"].ClientCancels != 1 {
		t.Fatalf("client cancel stats = total=%d providers=%+v aliases=%+v", stats.ClientCancelsTotal, stats.Providers["p"], stats.Aliases["a/one"])
	}
	if stats.CachedPromptTokensTotal != 7 || stats.Providers["p"].CachedPromptTokens != 7 || stats.Aliases["a/one"].CachedPromptTokens != 7 {
		t.Fatalf("cached token stats = total=%d providers=%+v aliases=%+v", stats.CachedPromptTokensTotal, stats.Providers["p"], stats.Aliases["a/one"])
	}
	if stats.StickySources["header:X-Session-ID"] != 1 || stats.StickySources["fingerprint"] != 1 {
		t.Fatalf("sticky sources = %+v", stats.StickySources)
	}
	if stats.ConfigReloads["rejected"] != 1 || stats.LastReload == nil || !strings.Contains(stats.LastReload.LastError, "nil") {
		t.Fatalf("reload stats = %+v last=%+v", stats.ConfigReloads, stats.LastReload)
	}
	if stats.ProviderTop1 != "p" || stats.ProviderTop1Share != 1 {
		t.Fatalf("provider top1 = %q %v", stats.ProviderTop1, stats.ProviderTop1Share)
	}

	// A no-op reload is recorded as skipped, and a changed reload as ok.
	cfgSkipped, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse clone: %v", err)
	}
	cfgSkipped.BudgetGuard.StoragePath = srv.currentCfg().BudgetGuard.StoragePath
	if err := srv.Reload(cfgSkipped); err != nil {
		t.Fatalf("no-op reload: %v", err)
	}
	cfgOK, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse changed: %v", err)
	}
	cfgOK.BudgetGuard.StoragePath = srv.currentCfg().BudgetGuard.StoragePath
	cfgOK.Aliases["a/two"] = cfgOK.Aliases["a/one"]
	if err := srv.Reload(cfgOK); err != nil {
		t.Fatalf("changed reload: %v", err)
	}
	stats = getStats(t, ts.URL)
	if stats.ConfigReloads["skipped"] != 1 || stats.ConfigReloads["ok"] != 1 {
		t.Fatalf("reload outcomes = %+v", stats.ConfigReloads)
	}
	if stats.LastReload == nil || stats.LastReload.LastError != "" {
		t.Fatalf("accepted reload must clear last error: %+v", stats.LastReload)
	}
}

func TestCachedPromptTokenParsing(t *testing.T) {
	u := parseUsageFromJSON([]byte(`{"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":40}}}`))
	if u == nil || u.cachedPromptTokens() != 40 {
		t.Fatalf("openai cached parse = %+v", u)
	}
	u = parseUsageFromSSELine([]byte(`data: {"usage":{"prompt_tokens":100,"completion_tokens":5,"cache_read_input_tokens":25}}`))
	if u == nil || u.cachedPromptTokens() != 25 {
		t.Fatalf("anthropic cached parse = %+v", u)
	}
	var nilUsage *usageInfo
	if nilUsage.cachedPromptTokens() != 0 {
		t.Fatal("nil usage must return 0 cached tokens")
	}
}

func TestStreamBreakCauseClassification(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		clientAbort bool
		ctxErr      error
		want        string
	}{
		{"client abort flag", io.ErrUnexpectedEOF, true, nil, "client_cancel"},
		{"context canceled", fmt.Errorf("write: %w", io.ErrClosedPipe), false, fmt.Errorf("canceled"), "client_cancel"},
		{"upstream eof", io.ErrUnexpectedEOF, false, nil, "upstream_eof"},
		{"idle timeout", fmt.Errorf("upstream stream idle timeout after 1s"), false, nil, "idle_timeout"},
		{"reset", fmt.Errorf("read tcp: wsarecv: An existing connection was forcibly closed"), false, nil, "upstream_reset"},
		{"other", fmt.Errorf("unexpected"), false, nil, "other"},
	}
	for _, tc := range cases {
		if got := classifyStreamBreakCause(tc.err, tc.clientAbort, tc.ctxErr); got != tc.want {
			t.Fatalf("%s: cause = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMaxTTFTSecAllowsFailoverBeforeServerTimeout(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n"))
		_, _ = w.Write([]byte("data: [DONE]\n"))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 10
  failover_deadline_sec: 5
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
  a/free:
    type: pool
    strategy: priority
    max_ttft_sec: 1
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, logs := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	start := time.Now()
	resp, body := doChat(t, ts.URL, `{"model":"a/free","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("max_ttft_sec did not cut first-token wait: %v", time.Since(start))
	}
	if !strings.Contains(logs.String(), "upstream first token timeout after 1s") {
		t.Fatalf("missing max_ttft timeout log: %s", logs.String())
	}
}

func TestMaxTTFTForPoolEntryOverridesAlias(t *testing.T) {
	alias := &config.Alias{
		MaxTTFTSec: 5,
		Pool: []config.PoolEntry{
			{Provider: "p1", Model: "m1", MaxTTFTSec: 2},
			{Provider: "p2", Model: "m2"},
		},
	}
	if got := maxTTFTFor(alias, candidate{provider: "p1", model: "m1"}); got != 2*time.Second {
		t.Fatalf("pool override = %v", got)
	}
	if got := maxTTFTFor(alias, candidate{provider: "p2", model: "m2"}); got != 5*time.Second {
		t.Fatalf("alias fallback = %v", got)
	}
}

func TestLatencyStrategyOrdersByObservedProviderTTFT(t *testing.T) {
	srv, _, _ := newFlowProxy(t, `
version: "1"
budget_guard:
  currency: RUB
providers:
  p1:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models: {m1: {upstream_name: m1}}
  p2:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models: {m2: {upstream_name: m2}}
  p3:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models: {m3: {upstream_name: m3}}
aliases:
  a/lat:
    type: pool
    strategy: latency
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 1}
      - {provider: p3, model: m3, priority: 1}
`)
	st := srv.currentState()
	alias := st.cfg.Aliases["a/lat"]
	// p1 has no sample; p2 is fastest, p3 slower.
	srv.stats.recordProviderTTFT("p3", 500)
	srv.stats.recordProviderTTFT("p2", 100)
	cands, _, allCooling := srv.selectCandidatesFiltered(st, "a/lat", alias, "", nil, routeFilter{})
	if allCooling || len(cands) != 3 {
		t.Fatalf("candidates = %+v allCooling=%v", cands, allCooling)
	}
	if cands[0].provider != "p2" || cands[1].provider != "p3" || cands[2].provider != "p1" {
		t.Fatalf("latency order = %+v", cands)
	}
}

func TestStatsResponseIncludesNewFieldsJSON(t *testing.T) {
	srv, _, _ := newFlowProxy(t, `
version: "1"
budget_guard: {currency: RUB}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models: {m: {upstream_name: m}}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`)
	srv.stats.recordStickySource("none")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	res, err := http.Get(ts.URL + "/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var raw map[string]any
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cached_prompt_tokens_total", "client_cancels_total", "provider_top1_share", "sticky_source_counts"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("/stats missing %q: %+v", key, raw)
		}
	}
}
