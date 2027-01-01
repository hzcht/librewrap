package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type syncedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *syncedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met within timeout")
}

func TestPoolCooldownSkipsRateLimitedCandidateAndSetsHeaders(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	var logs syncedBuffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, nil))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	assertHeader(t, resp, "X-Librewrap-Provider", "p2")
	assertHeader(t, resp, "X-Librewrap-Model", "m2")
	assertHeader(t, resp, "X-Librewrap-Attempts", "2")
	assertHeader(t, resp, "X-Librewrap-Cost", "0")
	requestID := resp.Header.Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("X-Request-ID must be set")
	}
	waitFor(t, func() bool {
		return strings.Contains(logs.String(), `"request_id":"`+requestID+`"`)
	})

	// p1 is cooling down now, so the next request must go straight to p2.
	resp2, body2 := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"again"}]}`, nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("second status = %d body=%s", resp2.StatusCode, body2)
	}
	assertHeader(t, resp2, "X-Librewrap-Provider", "p2")
	assertHeader(t, resp2, "X-Librewrap-Attempts", "1")
	if p1Calls.Load() != 1 || p2Calls.Load() != 2 {
		t.Fatalf("calls p1=%d p2=%d, want 1/2", p1Calls.Load(), p2Calls.Load())
	}
}

func assertHeader(t *testing.T, resp *http.Response, name, want string) {
	t.Helper()
	if got := resp.Header.Get(name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func TestAllPoolCandidatesCoolingShortCircuits(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`

	resp, data := doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "9" {
		t.Fatalf("first status=%d retry-after=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), data)
	}
	resp2, data2 := doChat(t, ts.URL, body, nil)
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("cooling status = %d body=%s", resp2.StatusCode, data2)
	}
	if resp2.Header.Get("Retry-After") != "7" {
		t.Fatalf("cooling Retry-After = %q, want 7", resp2.Header.Get("Retry-After"))
	}
	if !strings.Contains(string(data2), "free_pool_exhausted") {
		t.Fatalf("cooling error body = %s", data2)
	}
	assertHeader(t, resp2, "X-Librewrap-Attempts", "0")
	assertHeader(t, resp2, "X-Librewrap-Cost", "0")
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("cooling candidates must not be called: p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}

	var p500a, p500b atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p500a.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p500b.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer b.Close()
	srv5, _ := newTestProxy(t, a.URL, b.URL, paid.URL, "priority", false, 10)
	ts5 := httptest.NewServer(srv5.Handler())
	defer ts5.Close()
	r1, _ := doChat(t, ts5.URL, body, nil)
	r2, data5 := doChat(t, ts5.URL, body, nil)
	if r1.StatusCode != http.StatusBadGateway || r2.StatusCode != http.StatusBadGateway {
		t.Fatalf("5xx cooling statuses = %d/%d body=%s", r1.StatusCode, r2.StatusCode, data5)
	}
	if !strings.Contains(string(data5), "upstream_unavailable") {
		t.Fatalf("5xx cooling body = %s", data5)
	}
	assertHeader(t, r2, "X-Librewrap-Attempts", "0")
	if p500a.Load() != 1 || p500b.Load() != 1 {
		t.Fatalf("5xx cooling candidates must not be called: %d/%d", p500a.Load(), p500b.Load())
	}
}

func TestPoolHealthDisabledKeepsCallingCandidate(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	base, guard := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	disabled := false
	base.cfg.PoolHealth.Enabled = &disabled
	srv := New(base.cfg, guard, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if srv.health != nil {
		t.Fatal("disabled pool_health must leave health nil")
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`
	for i := 0; i < 2; i++ {
		resp, data := doChat(t, ts.URL, body, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, data)
		}
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 2 {
		t.Fatalf("calls p1=%d p2=%d, want 2/2", p1Calls.Load(), p2Calls.Load())
	}
}

func TestStreamUsageFallbackFromDeltasAndHeaders(t *testing.T) {
	paidUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"0123456789"}}]}`+"\n\n")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"0123456789"}}]}`+"\n\n")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"add","arguments":"{\"a\":1,\"b\":2}"}}]}}]}`+"\n\n")
		fl.Flush()
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer paidUpstream.Close()

	srv, guard := newTestProxy(t, paidUpstream.URL, paidUpstream.URL, paidUpstream.URL, "priority", false, 5)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := `{"model":"librewrap/premium","stream":true,"max_tokens":50,"messages":[{"role":"user","content":"hello"}]}`
	resp, data := doChat(t, ts.URL, body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, data)
	}
	assertHeader(t, resp, "X-Librewrap-Provider", "paid")
	assertHeader(t, resp, "X-Librewrap-Model", "ds")
	assertHeader(t, resp, "X-Librewrap-Attempts", "1")
	var reqBody map[string]any
	if err := json.Unmarshal([]byte(body), &reqBody); err != nil {
		t.Fatal(err)
	}
	input := estimateInputTokensFor(reqBody, []byte(body))
	wantReserved := costOf(srv.cfg.Providers["paid"].Models["ds"], input, 50)
	gotReserved, err := strconv.ParseFloat(resp.Header.Get("X-Librewrap-Cost"), 64)
	if err != nil || math.Abs(gotReserved-wantReserved) > 1e-12 {
		t.Fatalf("X-Librewrap-Cost = %q (err %v), want %v", resp.Header.Get("X-Librewrap-Cost"), err, wantReserved)
	}
	if !strings.Contains(string(data), `"0123456789"`) || !strings.Contains(string(data), "[DONE]") {
		t.Fatalf("stream body = %s", data)
	}
	// Deltas carry 36 chars (20 content + 3 tool name + 13 arguments);
	// chars_div_4 fallback = 36/4 + 1 = 10 completion tokens.
	wantCompletion := 10
	wantSpent := costOf(srv.cfg.Providers["paid"].Models["ds"], input, wantCompletion)
	if got := guard.Status().SpentToday; math.Abs(got-wantSpent) > 1e-12 {
		t.Fatalf("spent = %v, want %v", got, wantSpent)
	}
}

func TestNonRetryableErrorSetsResponseHeaders(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
	}))
	defer p1.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, p1.URL, paid.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, _ := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	assertHeader(t, resp, "X-Librewrap-Provider", "p1")
	assertHeader(t, resp, "X-Librewrap-Model", "m1")
	assertHeader(t, resp, "X-Librewrap-Attempts", "1")
	if resp.Header.Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID missing on upstream error")
	}
}

func TestResolveTokensStreamFallback(t *testing.T) {
	cases := []struct {
		name   string
		res    attemptResult
		in     int
		prompt int
		comp   int
	}{
		{"usage present", attemptResult{stream: true, outputChars: 100, usage: &usageInfo{PromptTokens: 10, CompletionTokens: 4}}, 50, 10, 4},
		{"usage without prompt", attemptResult{stream: true, outputChars: 100, usage: &usageInfo{CompletionTokens: 4}}, 50, 50, 4},
		{"stream empty fallback", attemptResult{stream: true}, 50, 50, 1},
		{"stream chars fallback", attemptResult{stream: true, outputChars: 40, relayedBytes: 9000}, 50, 50, 11},
		{"non-stream bytes fallback", attemptResult{outputChars: 999, relayedBytes: 40}, 50, 50, 11},
	}
	for _, tc := range cases {
		prompt, comp := resolveTokens(tc.res, tc.in)
		if prompt != tc.prompt || comp != tc.comp {
			t.Fatalf("%s: got (%d,%d), want (%d,%d)", tc.name, prompt, comp, tc.prompt, tc.comp)
		}
	}
}

func TestSSEOutputChars(t *testing.T) {
	if got := sseOutputChars([]byte("event: x\n")); got != 0 {
		t.Fatalf("non-data chars = %d", got)
	}
	for _, line := range []string{"data:\n", "data: [DONE]\n", "data: {bad\n", `data: {"choices":[]}` + "\n"} {
		if got := sseOutputChars([]byte(line)); got != 0 {
			t.Fatalf("line %q chars = %d, want 0", line, got)
		}
	}
	line := `data: {"choices":[{"delta":{"content":"ab","reasoning_content":"cde","refusal":"f","tool_calls":[{"function":{"name":"gh","arguments":"ijk"}}]}}]}` + "\n"
	if got := sseOutputChars([]byte(line)); got != 11 {
		t.Fatalf("delta chars = %d, want 11", got)
	}
}

func TestResponseHeaderJSONEncoding(t *testing.T) {
	w := httptest.NewRecorder()
	setLibrewrapHeaders(w, candidate{provider: "p", model: "m"}, 3, 0.125)
	raw, err := json.Marshal(w.Header())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"X-Librewrap-Provider", "X-Librewrap-Model", "0.125"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("headers JSON %s missing %q", raw, want)
		}
	}
}
