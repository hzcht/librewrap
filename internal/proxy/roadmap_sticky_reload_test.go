package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func proxyGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url) // #nosec G107 -- local test server
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func proxyPost(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", nil) // #nosec G107 -- local test server
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func TestStickySessionKeySources(t *testing.T) {
	srv, _ := newTestProxy(t, "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "round_robin", true, 100)
	alias := srv.currentCfg().Aliases["librewrap/free"]
	if key, src := srv.stickySessionKey(&config.Alias{Sticky: config.StickyConfig{Enabled: false}}, httptest.NewRequest(http.MethodPost, "/", nil), map[string]any{}); key != "" || src != "disabled" {
		t.Fatalf("disabled: got %q/%q", key, src)
	}
	newReq := func() *http.Request { return httptest.NewRequest(http.MethodPost, "/", nil) }
	headerReq := newReq()
	headerReq.Header.Set("X-Session-ID", "  abc  ")
	if key, src := srv.stickySessionKey(alias, headerReq, map[string]any{}); key != "h:abc" || src != "header:X-Session-ID" {
		t.Fatalf("header key=%q src=%q", key, src)
	}
	for _, tc := range []struct {
		body       map[string]any
		wantKey    string
		wantSource string
	}{
		{map[string]any{"prompt_cache_key": " pc1 "}, "b:prompt_cache_key:pc1", "body:prompt_cache_key"},
		{map[string]any{"user": "u1"}, "b:user:u1", "body:user"},
		{map[string]any{"metadata": map[string]any{"session_id": "s1"}}, "b:session_id:s1", "body:metadata.session_id"},
		{map[string]any{"metadata": map[string]any{"conversation_id": "c1"}}, "b:conversation_id:c1", "body:metadata.conversation_id"},
	} {
		if key, src := srv.stickySessionKey(alias, newReq(), tc.body); key != tc.wantKey || src != tc.wantSource {
			t.Fatalf("body %v: got %q/%q", tc.body, key, src)
		}
	}
	fpBody := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "topic"},
	}}
	key, src := srv.stickySessionKey(alias, newReq(), fpBody)
	if !strings.HasPrefix(key, "f:") || src != "fingerprint" {
		t.Fatalf("fingerprint key=%q src=%q", key, src)
	}
	chReq := httptest.NewRequest(http.MethodPost, "/", nil)
	chReq.RemoteAddr = "192.0.2.5:1111"
	chReq.Header.Set("Authorization", "Bearer x")
	key, src = srv.stickySessionKey(alias, chReq, map[string]any{})
	if !strings.HasPrefix(key, "c:") || src != "client_hash" {
		t.Fatalf("client hash key=%q src=%q", key, src)
	}
	noFallback := *alias
	noFallback.Sticky.FallbackToClientHash = false
	if key, src := srv.stickySessionKey(&noFallback, newReq(), map[string]any{}); key != "" || src != "none" {
		t.Fatalf("no fallback key=%q src=%q", key, src)
	}
}

func TestStickyLineageCompactionAndEviction(t *testing.T) {
	srv, _ := newTestProxy(t, "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "round_robin", true, 100)
	conv1 := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "sys1"},
		map[string]any{"role": "user", "content": "u1"},
		map[string]any{"role": "assistant", "content": "a1"},
		map[string]any{"role": "user", "content": "u2"},
	}}
	srv.pinWithLineage("librewrap/free", "k1", "p1", "m1", time.Minute, conv1)
	if got := srv.pinnedRefFor("librewrap/free", "k1", nil); got != "p1\x00m1" {
		t.Fatalf("exact pin = %q", got)
	}
	compacted := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "summary"},
		map[string]any{"role": "user", "content": "u2"},
	}}
	if got := srv.pinnedRefFor("librewrap/free", "k2", compacted); got != "p1\x00m1" {
		t.Fatalf("lineage pin = %q", got)
	}
	if got := srv.pinnedRefFor("librewrap/free", "k2", nil); got != "p1\x00m1" {
		t.Fatalf("migrated pin = %q", got)
	}
	srv.pinWithLineage("librewrap/free", "k2", "p1", "m1", time.Minute, nil)
	srv.stickyMu.Lock()
	entry := srv.sticky["librewrap/free|k2"]
	srv.stickyMu.Unlock()
	if entry.lastUser == "" || len(entry.hashes) < 4 {
		t.Fatalf("merged sticky entry lost lineage: hashes=%d lastUser=%q", len(entry.hashes), entry.lastUser)
	}
	srv.pinWithLineage("librewrap/free", "exp", "p1", "m1", -time.Second, nil)
	if got := srv.pinnedRefFor("librewrap/free", "exp", nil); got != "" {
		t.Fatalf("expired pin = %q", got)
	}
	if got := srv.pinnedRefFor("librewrap/free", "missing-copy", conv1); got != "p1\x00m1" {
		t.Fatalf("lineage scan for identical conversation = %q", got)
	}
	if got := srv.pinnedRefFor("librewrap/free", "other-alias-check", map[string]any{"messages": []any{}}); got != "" {
		t.Fatalf("empty conversation must not match lineage: %q", got)
	}

	// Eviction at maxStickyEntries keeps the map bounded.
	srv.stickyMu.Lock()
	srv.sticky = map[string]stickyEntry{}
	base := time.Now()
	for i := 0; i < maxStickyEntries; i++ {
		srv.sticky[fmt.Sprintf("librewrap/free|fill%d", i)] = stickyEntry{
			ref: "p1\x00m1", expires: base.Add(time.Hour + time.Duration(i)*time.Millisecond),
		}
	}
	srv.stickyMu.Unlock()
	srv.pinWithLineage("librewrap/free", "newkey", "p2", "m2", time.Minute, nil)
	srv.stickyMu.Lock()
	_, evicted := srv.sticky["librewrap/free|fill0"]
	_, added := srv.sticky["librewrap/free|newkey"]
	size := len(srv.sticky)
	srv.stickyMu.Unlock()
	if evicted || !added || size != maxStickyEntries {
		t.Fatalf("eviction: evicted=%v added=%v size=%d", evicted, added, size)
	}
}

func TestPromptCacheKeyStickinessRoundRobin(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p1Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"p1"}}]}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"p2"}}]}`))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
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
    strategy: round_robin
    sticky:
      enabled: true
      header: "X-Session-ID"
      fallback_to_client_hash: true
    pool:
      - {provider: p1, model: m1}
      - {provider: p2, model: m2}
`, p1.URL, p2.URL)
	srv, _, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, _ := doChat(t, ts.URL, `{"model":"a/free","prompt_cache_key":"pk1","messages":[{"role":"user","content":"first"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" {
		t.Fatalf("first provider=%q status=%d", resp.Header.Get("X-Librewrap-Provider"), resp.StatusCode)
	}
	resp, _ = doChat(t, ts.URL, `{"model":"a/free","prompt_cache_key":"pk1","messages":[{"role":"user","content":"different topic"}]}`, nil)
	if resp.Header.Get("X-Librewrap-Provider") != "p1" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("sticky second provider=%q attempts=%q", resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"))
	}
	resp, _ = doChat(t, ts.URL, `{"model":"a/free","prompt_cache_key":"pk2","messages":[{"role":"user","content":"third"}]}`, nil)
	if resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("new session provider=%q (want p2 via round robin)", resp.Header.Get("X-Librewrap-Provider"))
	}
	if p1Calls.Load() != 2 || p2Calls.Load() != 1 {
		t.Fatalf("calls p1=%d p2=%d", p1Calls.Load(), p2Calls.Load())
	}
	if !strings.Contains(logBuf.String(), "sticky session key source") || !strings.Contains(logBuf.String(), "body:prompt_cache_key") {
		t.Fatalf("log missing sticky source:\n%s", logBuf.String())
	}
}

func TestAdminReloadAndShutdownEndpoints(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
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
      m: {upstream_name: "m-up", context_window: 128000, max_output_tokens: 4096}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, upstream.URL)
	srv, guard, logBuf := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Non-loopback admin requests are forbidden without api_key.
	for _, path := range []string{"/admin/reload", "/admin/shutdown"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = "203.0.113.10:5555"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "loopback") {
			t.Fatalf("%s remote: code=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	// /stats is also loopback-only without api_key.
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	req.RemoteAddr = "203.0.113.10:5555"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(logBuf.String(), "stats denied") {
		t.Fatalf("stats remote: code=%d log=%s", rec.Code, logBuf.String())
	}

	// Without hooks the endpoints return 503.
	code, body := proxyPost(t, ts.URL+"/admin/reload")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "reload_unavailable") {
		t.Fatalf("reload no loader = %d %s", code, body)
	}
	code, body = proxyPost(t, ts.URL+"/admin/shutdown")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "shutdown_unavailable") {
		t.Fatalf("shutdown no hook = %d %s", code, body)
	}

	// Loader errors are rejected safely.
	srv.SetReloadLoader(func() (*config.Config, error) { return nil, errors.New("bad config") })
	code, body = proxyPost(t, ts.URL+"/admin/reload")
	if code != http.StatusBadRequest || !strings.Contains(body, "config_reload_rejected") || !strings.Contains(body, "bad config") {
		t.Fatalf("reload error = %d %s", code, body)
	}
	if !strings.Contains(logBuf.String(), "config reload rejected") {
		t.Fatalf("log missing reload rejection: %s", logBuf.String())
	}

	// Prepare a cooldown that must survive reload.
	oldCfg := srv.currentCfg()
	srv.getHealth().fail(candidate{provider: "p", model: "m"}, http.StatusTooManyRequests, "30")
	cfg2, err := config.Parse([]byte(yaml + `
  a/two:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`))
	if err != nil {
		t.Fatal(err)
	}
	cfg2.BudgetGuard.StoragePath = oldCfg.BudgetGuard.StoragePath
	cfg2.BudgetGuard.Limits.Daily = 5
	srv.SetReloadLoader(func() (*config.Config, error) { return cfg2, nil })
	code, body = proxyPost(t, ts.URL+"/admin/reload")
	if code != http.StatusOK || !strings.Contains(body, "config_loaded_at") {
		t.Fatalf("reload success = %d %s", code, body)
	}
	if st := guard.Status(); st.DailyLimit != 5 {
		t.Fatalf("guard limits not updated: %+v", st)
	}
	code, body = proxyGet(t, ts.URL+"/v1/models")
	if code != http.StatusOK || !strings.Contains(body, "a/two") || !strings.Contains(body, `"context_length":128000`) || !strings.Contains(body, `"max_output_tokens":4096`) {
		t.Fatalf("models after reload = %d %s", code, body)
	}
	stats := getStats(t, ts.URL)
	if len(stats.Cooldowns) != 1 || !stats.Cooldowns[0].Cooling || stats.ConfigLoadedAt == "" || stats.Version != Version {
		t.Fatalf("stats after reload = %+v", stats)
	}
	var health map[string]any
	code, body = proxyGet(t, ts.URL+"/healthz")
	if err := json.Unmarshal([]byte(body), &health); code != http.StatusOK || err != nil || health["service"] != "librewrap" || health["version"] != Version || health["started_at"] == "" {
		t.Fatalf("healthz = %d %s (%v)", code, body, err)
	}

	// Disable and re-enable pool health across reloads.
	disabled := false
	cfg3 := *cfg2
	cfg3.PoolHealth.Enabled = &disabled
	if err := srv.Reload(&cfg3); err != nil {
		t.Fatalf("reload disable health: %v", err)
	}
	if srv.getHealth() != nil {
		t.Fatal("health must be nil when pool_health disabled")
	}
	if err := srv.Reload(cfg2); err != nil {
		t.Fatalf("reload enable health: %v", err)
	}
	if srv.getHealth() == nil {
		t.Fatal("health must be recreated when pool_health enabled")
	}
	if err := srv.Reload(nil); err == nil {
		t.Fatal("nil reload must fail")
	}
	badListen := *cfg2
	badListen.Server = cfg2.Server
	badListen.Server.Listen = "127.0.0.1:19999"
	if err := srv.Reload(&badListen); err == nil || !strings.Contains(err.Error(), "server.listen") {
		t.Fatalf("reload listen change = %v", err)
	}
	badStorage := *cfg2
	badStorage.BudgetGuard = cfg2.BudgetGuard
	badStorage.BudgetGuard.StoragePath = "other.json"
	if err := srv.Reload(&badStorage); err == nil {
		t.Fatal("reload storage change must fail")
	}

	var shutdownCalled atomic.Bool
	srv.SetShutdownHook(func() { shutdownCalled.Store(true) })
	code, body = proxyPost(t, ts.URL+"/admin/shutdown")
	if code != http.StatusOK || !strings.Contains(body, "shutting_down") {
		t.Fatalf("shutdown = %d %s", code, body)
	}
	waitFor(t, shutdownCalled.Load)

	// With api_key set, bearer auth applies to all routes except /healthz.
	t.Setenv("FLOW_API", "api-secret")
	authYAML := strings.Replace(yaml, "server:\n  first_token_timeout_sec: 2", "server:\n  first_token_timeout_sec: 2", 1)
	authYAML = strings.Replace(authYAML, "version: \"1\"\n", "version: \"1\"\nserver:\n  api_key: \"${FLOW_API}\"\n", 1)
	authSrv, _, authLogs := newFlowProxy(t, authYAML)
	authTS := httptest.NewServer(authSrv.Handler())
	defer authTS.Close()
	code, body = proxyGet(t, authTS.URL+"/v1/models")
	if code != http.StatusUnauthorized || !strings.Contains(body, "invalid_api_key") {
		t.Fatalf("unauthorized models = %d %s", code, body)
	}
	if !strings.Contains(authLogs.String(), "invalid_api_key") || !strings.Contains(authLogs.String(), "request_id") {
		t.Fatalf("auth log missing fields: %s", authLogs.String())
	}
	if code, _ = proxyGet(t, authTS.URL+"/healthz"); code != http.StatusOK {
		t.Fatalf("healthz must stay public: %d", code)
	}
	authedReq, _ := http.NewRequest(http.MethodGet, authTS.URL+"/v1/models", nil)
	authedReq.Header.Set("Authorization", "Bearer api-secret")
	resp, err := http.DefaultClient.Do(authedReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer models = %d", resp.StatusCode)
	}
	remoteReq := httptest.NewRequest(http.MethodGet, "/stats", nil)
	remoteReq.RemoteAddr = "203.0.113.10:5555"
	remoteReq.Header.Set("Authorization", "Bearer api-secret")
	remoteRec := httptest.NewRecorder()
	authSrv.Handler().ServeHTTP(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusOK {
		t.Fatalf("remote authorized stats = %d %s", remoteRec.Code, remoteRec.Body.String())
	}
}
