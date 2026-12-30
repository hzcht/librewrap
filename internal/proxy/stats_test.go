package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func getStats(t *testing.T, baseURL string) statsResponse {
	t.Helper()
	resp, err := http.Get(baseURL + "/stats")
	if err != nil {
		t.Fatalf("GET /stats: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/stats status = %d", resp.StatusCode)
	}
	var out statsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode /stats: %v", err)
	}
	return out
}

func TestStatsCountersBudgetAndCooldowns(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 10)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	initial := getStats(t, ts.URL)
	if initial.UptimeSec < 0 || initial.Budget.Currency != "RUB" || initial.Budget.DailyLimit != 10 {
		t.Fatalf("initial /stats = %+v", initial)
	}
	if len(initial.Cooldowns) != 0 {
		t.Fatalf("initial cooldowns = %+v", initial.Cooldowns)
	}
	for _, alias := range []string{"librewrap/free", "librewrap/premium"} {
		if c, ok := initial.Aliases[alias]; !ok || c != (counters{}) {
			t.Fatalf("initial alias %s = %+v (ok=%v)", alias, c, ok)
		}
	}
	for _, prov := range []string{"p1", "p2", "paid"} {
		if c, ok := initial.Providers[prov]; !ok || c != (counters{}) {
			t.Fatalf("initial provider %s = %+v (ok=%v)", prov, c, ok)
		}
	}

	resp, body := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("free status=%d body=%s", resp.StatusCode, body)
	}
	afterFree := getStats(t, ts.URL)
	free := afterFree.Aliases["librewrap/free"]
	if free.Requests != 1 || free.Errors != 0 || free.Attempts != 2 || free.Cost != 0 {
		t.Fatalf("free alias counters = %+v", free)
	}
	p1c := afterFree.Providers["p1"]
	if p1c.Requests != 0 || p1c.Errors != 1 || p1c.Attempts != 1 {
		t.Fatalf("p1 counters = %+v", p1c)
	}
	p2c := afterFree.Providers["p2"]
	if p2c.Requests != 1 || p2c.Errors != 0 || p2c.Attempts != 1 {
		t.Fatalf("p2 counters = %+v", p2c)
	}
	if len(afterFree.Cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v", afterFree.Cooldowns)
	}
	cd := afterFree.Cooldowns[0]
	if cd.Provider != "p1" || cd.Model != "m1" || !cd.Cooling || cd.LastStatus != 429 || cd.Failures != 1 || cd.RetryAfterSec < 1 {
		t.Fatalf("cooldown = %+v", cd)
	}

	resp, body = doChat(t, ts.URL, `{"model":"librewrap/premium","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("premium status=%d body=%s", resp.StatusCode, body)
	}
	afterPaid := getStats(t, ts.URL)
	premium := afterPaid.Aliases["librewrap/premium"]
	if premium.Requests != 1 || premium.Errors != 0 || premium.Attempts != 1 ||
		premium.PromptTokens != 100 || premium.CompletionTokens != 20 || math.Abs(premium.Cost-0.14) > 1e-9 {
		t.Fatalf("premium counters = %+v", premium)
	}
	paidc := afterPaid.Providers["paid"]
	if paidc.Requests != 1 || paidc.Attempts != 1 || paidc.PromptTokens != 100 || paidc.CompletionTokens != 20 || math.Abs(paidc.Cost-0.14) > 1e-9 {
		t.Fatalf("paid provider counters = %+v", paidc)
	}
	if math.Abs(afterPaid.Budget.SpentToday-0.14) > 1e-9 {
		t.Fatalf("budget spent = %v", afterPaid.Budget.SpentToday)
	}
}

func TestStatsPreflightFailures(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer p2.Close()
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()

	srv, _ := newTestProxy(t, p1.URL, p2.URL, paid.URL, "priority", false, 0.01)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, _ := doChat(t, ts.URL, `{"model":"librewrap/premium","max_tokens":100,"messages":[{"role":"user","content":"hello"}]}`, nil)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("budget status = %d", resp.StatusCode)
	}
	r1, _ := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`, nil)
	if r1.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("first free status = %d", r1.StatusCode)
	}
	r2, _ := doChat(t, ts.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"hello"}]}`, nil)
	if r2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("cooling free status = %d", r2.StatusCode)
	}

	st := getStats(t, ts.URL)
	premium := st.Aliases["librewrap/premium"]
	if premium.Requests != 1 || premium.Errors != 1 || premium.Attempts != 0 {
		t.Fatalf("budget-denied counters = %+v", premium)
	}
	free := st.Aliases["librewrap/free"]
	if free.Requests != 2 || free.Errors != 2 || free.Attempts != 2 {
		t.Fatalf("free counters = %+v", free)
	}
	if p1Calls.Load() != 1 || p2Calls.Load() != 1 {
		t.Fatalf("cooling short-circuit called upstream: p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
	if st.Providers["paid"].Requests != 0 || st.Providers["paid"].Attempts != 0 || st.Providers["paid"].Errors != 0 {
		t.Fatalf("paid provider must stay zero: %+v", st.Providers["paid"])
	}
	if len(st.Cooldowns) != 2 || !st.Cooldowns[0].Cooling || !st.Cooldowns[1].Cooling {
		t.Fatalf("cooldowns = %+v", st.Cooldowns)
	}
	if st.Budget.SpentToday != 0 {
		t.Fatalf("spent = %v", st.Budget.SpentToday)
	}
}

func TestStatsLoopbackAndAuth(t *testing.T) {
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 10)
	handler := srv.Handler()

	cases := []struct {
		remote string
		want   int
	}{
		{"127.0.0.1:1234", http.StatusOK},
		{"[::1]:1234", http.StatusOK},
		{"203.0.113.9:1234", http.StatusForbidden},
		{"localhost:1234", http.StatusForbidden},
		{"", http.StatusForbidden},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/stats", nil)
		req.RemoteAddr = tc.remote
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("remote %q status = %d, want %d body=%s", tc.remote, rec.Code, tc.want, rec.Body.String())
		}
		if tc.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), "loopback") {
			t.Fatalf("forbidden body = %s", rec.Body.String())
		}
	}

	srv.cfg.Server.APIKey = "topsecret"
	authHandler := srv.Handler()
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	rec := httptest.NewRecorder()
	authHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /stats status = %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/stats", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("Authorization", "Bearer topsecret")
	rec = httptest.NewRecorder()
	authHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated /stats status = %d body=%s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec = httptest.NewRecorder()
	authHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz must stay public: %d", rec.Code)
	}
}

func TestStatsTrackerDynamicAndNilHealth(t *testing.T) {
	tracker := newStatsTracker(&config.Config{}, time.Now())
	tracker.recordRequestDetail("dynamic", 1, true, 0, "", 1, 2, 0.5, 0, 0)
	tracker.recordAttempt("prov", true)
	tracker.recordAttempt("prov", false)
	tracker.recordProviderUsage("", 9, 9, 9)
	tracker.recordProviderUsage("prov", 1, 2, 0.5)
	aliases, providers, _, _, _, _, _, _ := tracker.snapshot()
	if c := aliases["dynamic"]; c.Requests != 1 || c.Attempts != 1 || c.PromptTokens != 1 || c.CompletionTokens != 2 || c.Cost != 0.5 {
		t.Fatalf("dynamic alias = %+v", c)
	}
	if c := providers["prov"]; c.Requests != 1 || c.Errors != 1 || c.Attempts != 2 || c.Cost != 0.5 {
		t.Fatalf("dynamic provider = %+v", c)
	}
	var nilHealth *candidateHealth
	if got := nilHealth.snapshot(); len(got) != 0 {
		t.Fatalf("nil health snapshot = %+v", got)
	}
	srv, _ := newTestProxy(t, "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "priority", false, 1)
	srv.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv.health = nil
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cooldowns":[]`) {
		t.Fatalf("disabled health stats = %d %s", rec.Code, rec.Body.String())
	}
}
