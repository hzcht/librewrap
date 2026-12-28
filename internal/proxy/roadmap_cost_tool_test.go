package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUnexpectedCostDetectedAndEjected(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"cost":0.005}}`))
	}))
	defer upstream.Close()
	baseYAML := func(poolHealth string) string {
		return fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
pool_health:
%s
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m-up", cost_per_1m_input: 0, cost_per_1m_output: 0}
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, poolHealth, upstream.URL)
	}
	t.Run("eject default", func(t *testing.T) {
		srv, _, logBuf := newFlowProxy(t, baseYAML("  base_cooldown_sec: 30\n  max_cooldown_sec: 300"))
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("first status=%d body=%s", resp.StatusCode, body)
		}
		stats := getStats(t, ts.URL)
		if stats.UnexpectedCost.Count != 1 || stats.UnexpectedCost.TotalValue != 0.005 {
			t.Fatalf("unexpected cost stats = %+v", stats.UnexpectedCost)
		}
		if stats.Aliases["librewrap/free"].UnexpectedCost != 1 || stats.Providers["p"].UnexpectedCost != 1 {
			t.Fatalf("unexpected cost counters alias=%+v provider=%+v", stats.Aliases["librewrap/free"], stats.Providers["p"])
		}
		if len(stats.Cooldowns) != 1 || stats.Cooldowns[0].LastStatus != http.StatusPaymentRequired || !stats.Cooldowns[0].Cooling {
			t.Fatalf("cooldowns = %+v", stats.Cooldowns)
		}
		if !strings.Contains(logBuf.String(), "unexpected cost on zero-cost pool model") {
			t.Fatalf("log missing unexpected cost warning:\n%s", logBuf.String())
		}
		resp, body = doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"again"}]}`, nil)
		if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
			t.Fatalf("second status=%d body=%s", resp.StatusCode, body)
		}
		if calls.Load() != 1 {
			t.Fatalf("ejected candidate called again: %d", calls.Load())
		}
	})
	t.Run("eject disabled", func(t *testing.T) {
		calls.Store(0)
		srv, _, _ := newFlowProxy(t, baseYAML("  eject_on_paid_usage: false"))
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		for range 2 {
			resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
		}
		stats := getStats(t, ts.URL)
		if stats.UnexpectedCost.Count != 2 || len(stats.Cooldowns) != 0 {
			t.Fatalf("stats unexpected=%+v cooldowns=%+v", stats.UnexpectedCost, stats.Cooldowns)
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d", calls.Load())
		}
	})
}

func TestBadToolJSONCountersNonStreamAndStream(t *testing.T) {
	var streamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"model":"invalid-stream"`):
			streamCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{bad\"}}]}}]}\n"))
			_, _ = w.Write([]byte("data: [DONE]\n"))
		case strings.Contains(body, `"model":"valid-stream"`):
			streamCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"read_file\",\"arguments\":\"{}\"}}]}}]}\n"))
			_, _ = w.Write([]byte("data: [DONE]\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"kept","tool_calls":[{"function":{"name":"read_file","arguments":"{oops"}}]}}]}`))
		}
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      mjson: {upstream_name: "json-bad"}
      mbadstream: {upstream_name: "invalid-stream"}
      mgoodstream: {upstream_name: "valid-stream"}
aliases:
  a/json:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: mjson}]
  a/badstream:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: mbadstream}]
  a/goodstream:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: mgoodstream}]
`, upstream.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	const nonStreamBody = `{"choices":[{"message":{"content":"kept","tool_calls":[{"function":{"name":"read_file","arguments":"{oops"}}]}}]}`
	resp, body := doChat(t, ts.URL, `{"model":"a/json","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || string(body) != nonStreamBody {
		t.Fatalf("non-stream response modified: status=%d body=%s", resp.StatusCode, body)
	}
	stats := getStats(t, ts.URL)
	if stats.BadToolJSONTotal != 1 || stats.Aliases["a/json"].BadToolJSON != 1 || stats.Providers["p"].BadToolJSON != 1 {
		t.Fatalf("bad tool json stats = %+v", stats)
	}

	resp, body = doChat(t, ts.URL, `{"model":"a/badstream","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"arguments":"{\"path\":"`) || !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("bad stream response: status=%d body=%s", resp.StatusCode, body)
	}
	stats = getStats(t, ts.URL)
	if stats.BadToolJSONTotal != 2 || stats.Aliases["a/badstream"].BadToolJSON != 1 || stats.Providers["p"].BadToolJSON != 2 {
		t.Fatalf("bad stream stats = %+v", stats)
	}
	resp, body = doChat(t, ts.URL, `{"model":"a/goodstream","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("good stream response: status=%d body=%s", resp.StatusCode, body)
	}
	stats = getStats(t, ts.URL)
	if stats.BadToolJSONTotal != 2 {
		t.Fatalf("valid stream incremented bad tool json: %d", stats.BadToolJSONTotal)
	}
	if streamCalls.Load() != 2 {
		t.Fatalf("stream calls = %d", streamCalls.Load())
	}
	if !strings.Contains(logBuf.String(), `"bad_tool_json":1`) {
		t.Fatalf("log missing bad_tool_json attribute:\n%s", logBuf.String())
	}

	// Cost-only usage in SSE is recognized.
	usage := parseUsageFromSSELine([]byte("data: {\"usage\":{\"cost\":0.01}}"))
	if usage == nil || usage.Cost == nil || *usage.Cost != 0.01 {
		t.Fatalf("cost-only SSE usage = %+v", usage)
	}
}
