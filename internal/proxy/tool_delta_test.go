package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolAccumulatorDetectsMissingIDOrName(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  int
	}{
		{
			name: "valid first delta with id and name",
			lines: []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"ping","arguments":"{"}}]}}]}`,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}}]}`,
			},
			want: 0,
		},
		{
			name: "first delta lacks id",
			lines: []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"ping","arguments":"{}"}}]}}]}`,
			},
			want: 1,
		},
		{
			name: "first delta lacks name",
			lines: []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]}}]}`,
			},
			want: 1,
		},
		{
			name: "first delta lacks both",
			lines: []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`,
			},
			want: 1,
		},
		{
			name: "parallel calls one broken",
			lines: []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"a","arguments":"{}"}},{"index":1,"function":{"arguments":"{}"}}]}}]}`,
			},
			want: 1,
		},
	}
	for _, tc := range cases {
		var acc toolAccumulator
		for _, line := range tc.lines {
			acc.observe([]byte(line))
		}
		if got := acc.missingIDNameCount(); got != tc.want {
			t.Fatalf("%s: missingIDNameCount = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestBadToolDeltaRecordedMetricsAndLog(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]}}]}\n")
		_, _ = io.WriteString(w, "data: [DONE]\n")
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard: {currency: RUB}
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, upstream.URL)
	srv, _, logs := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/one","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	stats := getStats(t, ts.URL)
	if stats.BadToolDeltaTotal != 1 || stats.Providers["p"].BadToolDelta != 1 || stats.Aliases["a/one"].BadToolDelta != 1 {
		t.Fatalf("bad tool delta stats = total=%d providers=%+v aliases=%+v", stats.BadToolDeltaTotal, stats.Providers["p"], stats.Aliases["a/one"])
	}
	if len(stats.RecentRequests) == 0 || stats.RecentRequests[0].BadToolDelta != 1 {
		t.Fatalf("recent request missing bad_tool_delta: %+v", stats.RecentRequests)
	}
	if !strings.Contains(logs.String(), `"msg":"streamed tool call delta missing id or name"`) || !strings.Contains(logs.String(), `"bad_tool_delta":1`) {
		t.Fatalf("missing bad tool delta log: %s", logs.String())
	}
	metrics, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = metrics.Body.Close() }()
	raw, _ := io.ReadAll(metrics.Body)
	text := string(raw)
	for _, want := range []string{
		"librewrap_bad_tool_delta_total 1",
		`librewrap_provider_bad_tool_delta_total{provider="p"} 1`,
		`librewrap_alias_bad_tool_delta_total{alias="a/one"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}
}
