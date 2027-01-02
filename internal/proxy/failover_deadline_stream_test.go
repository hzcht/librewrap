package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func streamDeadlineYAML(p1URL, p2URL string) string {
	return fmt.Sprintf(`
version: "1"
server:
  failover_deadline_sec: 1
  first_token_timeout_sec: 3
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
  librewrap/free:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1URL, p2URL)
}

func TestStreamHeaderWaitBoundedByFailoverDeadline(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"late\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer p2.Close()

	srv, _, _ := newFlowProxy(t, streamDeadlineYAML(p1.URL, p2.URL))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	start := time.Now()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if elapsed < 800*time.Millisecond || elapsed > 1600*time.Millisecond {
		t.Fatalf("elapsed = %v, want about 1s failover deadline", elapsed)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 0 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestStreamFirstTokenWaitClampedToRemainingFailoverDeadline(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"late\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer p2.Close()

	srv, _, _ := newFlowProxy(t, streamDeadlineYAML(p1.URL, p2.URL))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	start := time.Now()
	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if elapsed < 800*time.Millisecond || elapsed > 1600*time.Millisecond {
		t.Fatalf("elapsed = %v, want about 1s failover deadline", elapsed)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 0 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}
