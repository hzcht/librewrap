package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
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

func testConfigYAML(p1URL, p2URL, paidURL, strategy string, sticky bool, daily string) string {
	return fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 2
budget_guard:
  currency: RUB
  limits:
    daily: %s
    monthly: 1000
providers:
  p1:
    base_url: %q
    api_key: "${TEST_KEY_1}"
    models:
      m1:
        upstream_name: "upstream-m1"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
  p2:
    base_url: %q
    api_key: "${TEST_KEY_2}"
    models:
      m2:
        upstream_name: "upstream-m2"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
  paid:
    base_url: %q
    api_key: "${TEST_KEY_3}"
    trust_usage_cost: true
    models:
      ds:
        upstream_name: "deepseek-upstream"
        cost_per_1m_input: 1000
        cost_per_1m_output: 2000
aliases:
  librewrap/free:
    type: pool
    strategy: %s
    sticky:
      enabled: %t
      header: "X-Session-ID"
      fallback_to_client_hash: true
    pool:
      - provider: p1
        model: m1
        priority: 1
      - provider: p2
        model: m2
        priority: 2
  librewrap/premium:
    type: direct
    provider: paid
    model: ds
    budget_guard_enforced: true
`, daily, p1URL, p2URL, paidURL, strategy, sticky)
}

func newTestProxy(t *testing.T, p1URL, p2URL, paidURL, strategy string, sticky bool, daily float64) (*Server, *budget.Guard) {
	t.Helper()
	t.Setenv("TEST_KEY_1", "key1")
	t.Setenv("TEST_KEY_2", "key2")
	t.Setenv("TEST_KEY_3", "key3")
	cfg, err := config.Parse([]byte(testConfigYAML(p1URL, p2URL, paidURL, strategy, sticky, fmt.Sprintf("%g", daily))))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, guard, logger), guard
}

func doChat(t *testing.T, baseURL, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, data
}

func TestFailoverStreamingWithUsage(t *testing.T) {
	var p1Calls, p2Calls, paidCalls atomic.Int32
	var p2Body atomic.Value

	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		p2Body.Store(b)
		if got := r.Header.Get("Authorization"); got != "Bearer key2" {
			t.Errorf("upstream auth = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, ": keepalive\n\n")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"hi"}}]}`+"\n\n")
		fl.Flush()
		_, _ = fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paidCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer paid.Close()

	srv, guard := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", true, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","stream":true,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(string(body), `"hi"`) || !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("unexpected stream body: %s", body)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 || paidCalls.Load() != 0 {
		t.Fatalf("calls p1=%d p2=%d paid=%d", p1Calls.Load(), p2Calls.Load(), paidCalls.Load())
	}
	var fwd map[string]any
	raw, _ := p2Body.Load().([]byte)
	if err := json.Unmarshal(raw, &fwd); err != nil {
		t.Fatalf("forwarded body: %v", err)
	}
	if fwd["model"] != "upstream-m2" {
		t.Fatalf("forwarded model = %v", fwd["model"])
	}
	so, _ := fwd["stream_options"].(map[string]any)
	if so == nil || so["include_usage"] != true {
		t.Fatalf("stream_options = %#v", fwd["stream_options"])
	}
	if st := guard.Status(); st.SpentToday != 0 {
		t.Fatalf("free pool spent = %v", st.SpentToday)
	}
}

func TestPoolExhaustedReturns429(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p2.Close()
	var paidCalls atomic.Int32
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paidCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") != "9" {
		t.Fatalf("Retry-After = %q", resp.Header.Get("Retry-After"))
	}
	var envelope struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("error json: %v (%s)", err, body)
	}
	if envelope.Error.Code != "free_pool_exhausted" || envelope.Error.Type != "rate_limit_exceeded" {
		t.Fatalf("error = %+v", envelope.Error)
	}
	if paidCalls.Load() != 0 {
		t.Fatalf("paid provider called %d times", paidCalls.Load())
	}
}

func TestBudgetGuardReturns402WithoutUpstreamCall(t *testing.T) {
	var paidCalls atomic.Int32
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paidCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer paid.Close()
	srv, _ := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 0.01)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/premium","max_tokens":100,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	var envelope struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	if envelope.Error.Type != "budget_exceeded" || envelope.Error.Code != "payment_required" {
		t.Fatalf("error = %+v (%s)", envelope.Error, body)
	}
	if paidCalls.Load() != 0 {
		t.Fatalf("paid provider called %d times", paidCalls.Load())
	}
}

func TestPremiumCommitsActualCost(t *testing.T) {
	var paidCalls atomic.Int32
	var lastBody atomic.Value
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paidCalls.Add(1)
		b, _ := io.ReadAll(r.Body)
		lastBody.Store(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer paid.Close()
	srv, guard := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 5)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/premium","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	if paidCalls.Load() != 1 {
		t.Fatalf("paid calls = %d", paidCalls.Load())
	}
	var fwd map[string]any
	raw, _ := lastBody.Load().([]byte)
	_ = json.Unmarshal(raw, &fwd)
	if fwd["model"] != "deepseek-upstream" {
		t.Fatalf("forwarded model = %v", fwd["model"])
	}
	want := 0.14
	if got := guard.Status().SpentToday; math.Abs(got-want) > 1e-9 {
		t.Fatalf("spent = %v, want %v", got, want)
	}
}

func TestStickySessionAndFailoverRepin(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	var p1Fail atomic.Bool
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		if p1Fail.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from-p1"}}]}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from-p2"}}]}`))
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", true, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	hdr := map[string]string{"X-Session-ID": "sess-1"}
	body := `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`

	_, b1 := doChat(t, ts.URL, body, hdr)
	if !strings.Contains(string(b1), "from-p1") {
		t.Fatalf("first response: %s", b1)
	}
	_, b2 := doChat(t, ts.URL, body, hdr)
	if !strings.Contains(string(b2), "from-p1") {
		t.Fatalf("second response: %s", b2)
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 0 {
		t.Fatalf("after sticky: p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
	p1Fail.Store(true)
	resp3, b3 := doChat(t, ts.URL, body, hdr)
	if resp3.StatusCode != http.StatusOK || !strings.Contains(string(b3), "from-p2") {
		t.Fatalf("failover response status=%d body=%s", resp3.StatusCode, b3)
	}
	_, b4 := doChat(t, ts.URL, body, hdr)
	if !strings.Contains(string(b4), "from-p2") {
		t.Fatalf("re-pinned response: %s", b4)
	}
	if p1Calls.Load() != 3 || p2Calls.Load() != 2 {
		t.Fatalf("after repin: p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}

func TestRoundRobinNewSessions(t *testing.T) {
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
	for i := 0; i < 4; i++ {
		hdr := map[string]string{"X-Session-ID": fmt.Sprintf("s-%d", i)}
		resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hi"}]}`, hdr)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, body)
		}
		time.Sleep(1 * time.Millisecond)
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 2 {
		t.Fatalf("round robin calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
}
