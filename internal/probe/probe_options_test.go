package probe

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func sseStream(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\n")
	}
	return b.String()
}

func TestProbeToolsNonStream(t *testing.T) {
	var saw map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		saw = req
		tools, _ := req["tools"].([]any)
		switch len(tools) {
		case 0:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req["model"] {
		case "ok":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]}}]}`))
		case "no-tools":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"plain"}}]}`))
		case "bad-args":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"function":{"name":"read_file","arguments":"{oops"}}]}}]}`))
		default:
			_, _ = w.Write([]byte(`not json`))
		}
	}))
	defer upstream.Close()

	cases := []struct {
		model string
		want  string
	}{
		{"ok", StatusOK},
		{"no-tools", StatusError},
		{"bad-args", StatusError},
		{"bad-json", StatusError},
	}
	for _, tc := range cases {
		cfg := &config.Config{Providers: map[string]*config.Provider{
			"p": testProvider(upstream.URL, "k", map[string]*config.Model{"m": {UpstreamName: tc.model}}),
		}}
		results := RunWithOptions(context.Background(), cfg, nil, Options{Tools: true})
		if len(results) != 1 || results[0].Status != tc.want {
			t.Fatalf("%s: results = %+v", tc.model, results)
		}
		if tc.model == "no-tools" && !strings.Contains(results[0].Error, "no tool calls") {
			t.Fatalf("no-tools error = %q", results[0].Error)
		}
		if tc.model == "bad-args" && !strings.Contains(results[0].Error, "invalid tool call arguments") {
			t.Fatalf("bad-args error = %q", results[0].Error)
		}
		if tc.model == "bad-json" && !strings.Contains(results[0].Error, "invalid JSON") {
			t.Fatalf("bad-json error = %q", results[0].Error)
		}
	}
	if saw["tool_choice"] != "auto" || saw["max_tokens"] != float64(256) {
		t.Fatalf("tools payload = %#v", saw)
	}
}

func TestProbeStreamContentAndTools(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["stream"] != true {
			t.Errorf("stream flag = %v", req["stream"])
		}
		if opts, _ := req["stream_options"].(map[string]any); opts["include_usage"] != true {
			t.Errorf("stream_options = %#v", req["stream_options"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch req["model"] {
		case "content":
			_, _ = w.Write([]byte(sseStream(
				`: keepalive`,
				`data: {"choices":[{"delta":{"content":"hi"}}]}`,
				``,
				`data: [DONE]`,
			)))
		case "tools":
			_, _ = w.Write([]byte(sseStream(
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_file","arguments":"{\"pa"}}]}}]}`,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"th\":\"README.md\"}"}}]}}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
				`data: [DONE]`,
			)))
		case "tools-noargs":
			_, _ = w.Write([]byte(sseStream(
				`data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"read_file","arguments":"{bad"}}]}}]}`,
				`data: [DONE]`,
			)))
		case "tools-none":
			_, _ = w.Write([]byte(sseStream(
				`data: {"choices":[{"delta":{"content":"nope"}}]}`,
				`data: [DONE]`,
			)))
		case "empty":
			_, _ = w.Write([]byte(": only comment\n"))
		case "badsse":
			_, _ = w.Write([]byte("data: not-json\n"))
		case "eof-no-done":
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"x"}}]}`))
		case "huge":
			chunk := `data: {"choices":[{"delta":{"content":"` + strings.Repeat("x", 64<<10) + `"}}]}` + "\n"
			for range 20 {
				_, _ = w.Write([]byte(chunk))
			}
		default:
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer upstream.Close()

	run := func(model string, opts Options) Result {
		cfg := &config.Config{Providers: map[string]*config.Provider{
			"p": testProvider(upstream.URL, "k", map[string]*config.Model{"m": {UpstreamName: model}}),
		}}
		res := RunWithOptions(context.Background(), cfg, nil, opts)
		if len(res) != 1 {
			t.Fatalf("%s: results = %+v", model, res)
		}
		return res[0]
	}
	if r := run("content", Options{Stream: true}); r.Status != StatusOK || r.TTFTMS < 0 || r.HTTPStatus != 200 {
		t.Fatalf("content stream = %+v", r)
	}
	if r := run("tools", Options{Stream: true, Tools: true}); r.Status != StatusOK {
		t.Fatalf("tools stream = %+v", r)
	}
	if r := run("tools-noargs", Options{Stream: true, Tools: true}); r.Status != StatusError || !strings.Contains(r.Error, "invalid tool call arguments") {
		t.Fatalf("tools-noargs stream = %+v", r)
	}
	if r := run("tools-none", Options{Stream: true, Tools: true}); r.Status != StatusError || !strings.Contains(r.Error, "no tool calls") {
		t.Fatalf("tools-none stream = %+v", r)
	}
	if r := run("empty", Options{Stream: true}); r.Status != StatusError || !strings.Contains(r.Error, "no SSE data chunk") {
		t.Fatalf("empty stream = %+v", r)
	}
	if r := run("badsse", Options{Stream: true}); r.Status != StatusError || !strings.Contains(r.Error, "invalid SSE chunk JSON") {
		t.Fatalf("badsse stream = %+v", r)
	}
	if r := run("eof-no-done", Options{Stream: true}); r.Status != StatusOK {
		t.Fatalf("eof-no-done stream = %+v", r)
	}
	if r := run("huge", Options{Stream: true}); r.Status != StatusError || !strings.Contains(r.Error, "exceeded") {
		t.Fatalf("huge stream = %+v", r)
	}
	if r := run("rate", Options{Stream: true}); r.Status != StatusError || r.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("rate stream = %+v", r)
	}
}

func TestProbeStreamReadError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(failingReader{}),
		}, nil
	})}
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": testProvider("http://example.invalid", "k", map[string]*config.Model{"m": {UpstreamName: "up"}}),
	}}
	results := RunWithOptions(context.Background(), cfg, client, Options{Stream: true})
	if len(results) != 1 || results[0].Status != StatusError || !strings.Contains(results[0].Error, "read probe stream") {
		t.Fatalf("stream read error result = %+v", results)
	}
}
