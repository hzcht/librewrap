package proxy

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPremiumUsesTrustedUsageCost(t *testing.T) {
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.0123}}`))
	}))
	defer paid.Close()
	srv, guard := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 5)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/premium","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	if got := guard.Status().SpentToday; math.Abs(got-0.0123) > 1e-9 {
		t.Fatalf("spent = %v, want trusted provider cost 0.0123", got)
	}
}

func TestConversationFingerprintStickyAndRotation(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	mk := func(counter *atomic.Int32, text string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, text)
		}))
	}
	p1 := mk(&p1Calls, "one")
	defer p1.Close()
	p2 := mk(&p2Calls, "two")
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "round_robin", true, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	a1 := `{"model":"librewrap/free","messages":[{"role":"system","content":"sys"},{"role":"user","content":"topic A"}]}`
	a2 := `{"model":"librewrap/free","messages":[{"role":"system","content":"sys"},{"role":"user","content":"topic A"},{"role":"assistant","content":"one"},{"role":"user","content":"continue"}]}`
	b1 := `{"model":"librewrap/free","messages":[{"role":"system","content":"sys"},{"role":"user","content":"topic B"}]}`
	_, b := doChat(t, ts.URL, a1, nil)
	if !strings.Contains(string(b), "one") {
		t.Fatalf("first response: %s", b)
	}
	_, b = doChat(t, ts.URL, a2, nil)
	if !strings.Contains(string(b), "one") {
		t.Fatalf("continued conversation must stay pinned: %s", b)
	}
	_, b = doChat(t, ts.URL, b1, nil)
	if !strings.Contains(string(b), "two") {
		t.Fatalf("new conversation should rotate to p2: %s", b)
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestRequestValidationErrors(t *testing.T) {
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cases := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"invalid json", `{bad`, http.StatusBadRequest, "invalid_json"},
		{"null body", `null`, http.StatusBadRequest, "invalid_json"},
		{"array body", `[]`, http.StatusBadRequest, "invalid_json"},
		{"unknown model", `{"model":"nope","messages":[]}`, http.StatusNotFound, "model_not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := doChat(t, ts.URL, tc.body, nil)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d body=%s", resp.StatusCode, body)
			}
			var env struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &env); err != nil || env.Error.Code != tc.code {
				t.Fatalf("error code = %+v want %q body=%s", env.Error, tc.code, body)
			}
		})
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/chat/completions", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(resp.Body)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET chat status = %d", resp.StatusCode)
	}
}

func TestNonRetryableUpstreamErrorPassthrough(t *testing.T) {
	var p2Calls atomic.Int32
	upstreamErr := `{"error":{"message":"bad request","type":"invalid_request_error"}}`
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(upstreamErr))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest || string(body) != upstreamErr {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if p2Calls.Load() != 0 {
		t.Fatalf("p2 must not be called on non-retryable error")
	}
}

func TestNonRetryableEmptyErrorBodySynthesized(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer p1.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, p1.URL, paid.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "upstream_error") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestStreamWithoutDataChunkFailsOver(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ": keepalive\n\n")
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"second"}}]}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "second") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestFirstTokenTimeoutFailsOver(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"after-timeout"}}]}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	srv.cfg.Server.FirstTokenTimeoutSec = 1
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "after-timeout") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestStreamMidErrorDoesNotFailOver(t *testing.T) {
	var p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "1000")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "partial") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if p2Calls.Load() != 0 {
		t.Fatalf("p2 must not be called after stream started: %d", p2Calls.Load())
	}
}

func TestPoolAllNetworkErrorsReturns502(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url1 := p1.URL
	p1.Close()
	srv, _ := newTestProxy(t, url1, url1, url1, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}
