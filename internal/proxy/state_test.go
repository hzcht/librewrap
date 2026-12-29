package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersistedBalancedLoadSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	p1 := newProviderServer(t, 0, `{"choices":[{"message":{"content":"one"}}]}`, false)
	p2 := newProviderServer(t, 0, `{"choices":[{"message":{"content":"two"}}]}`, false)
	yaml := fmt.Sprintf(`
version: "1"
server:
  state_file: %q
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
    strategy: balanced
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 1}
`, statePath, p1.srv.URL, p2.srv.URL)
	srv1, _, _ := newFlowProxy(t, yaml)
	// Record a stream-break timestamp too; ensure it round-trips.
	now := time.Now()
	srv1.breakMu.Lock()
	srv1.streamBreaks[healthKey(candidate{provider: "p1", model: "m1"})] = []time.Time{now}
	srv1.breakMu.Unlock()
	ts1 := httptest.NewServer(srv1.Handler())
	resp, body := doChat(t, ts1.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"SECRET_PROMPT_ONE"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p1" {
		t.Fatalf("first server response status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	ts1.Close()
	if err := srv1.FlushState(); err != nil {
		t.Fatalf("FlushState: %v", err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, `"provider_load"`) || !strings.Contains(text, `"stream_breaks"`) || !strings.Contains(text, `"version": 1`) {
		t.Fatalf("state file missing fields:\n%s", text)
	}
	for _, secret := range []string{"flow-key", "SECRET_PROMPT_ONE", `"messages"`} {
		if strings.Contains(text, secret) {
			t.Fatalf("state file leaked %q:\n%s", secret, text)
		}
	}

	// A fresh server loads the persisted load counters: p1 already has 1
	// attempt today, so the balanced strategy selects p2 first.
	srv2, _, _ := newFlowProxy(t, yaml)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	resp, body = doChat(t, ts2.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"two"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("after restart status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	srv2.breakMu.Lock()
	breaks := len(srv2.streamBreaks[healthKey(candidate{provider: "p1", model: "m1"})])
	srv2.breakMu.Unlock()
	if breaks != 1 {
		t.Fatalf("persisted stream breaks = %d, want 1", breaks)
	}
}

func TestPersistedQuotaAndCooldownSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	p1 := newProviderServer(t, http.StatusTooManyRequests, `{"error":{"message":"free_tier_limit_reached; reset in 3600 seconds"}}`, false)
	p2 := newProviderServer(t, 0, `{"choices":[{"message":{"content":"ok"}}]}`, false)
	yaml := fmt.Sprintf(`
version: "1"
server:
  state_file: %q
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    max_requests_per_day: 1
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
`, statePath, p1.srv.URL, p2.srv.URL)
	srv1, _, _ := newFlowProxy(t, yaml)
	ts1 := httptest.NewServer(srv1.Handler())
	resp, body := doChat(t, ts1.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"private prompt"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first server status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	ts1.Close()
	if err := srv1.FlushState(); err != nil {
		t.Fatalf("FlushState: %v", err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"provider_quota"`, `"quota_exhausted"`, `"cooldowns"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("state missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "private prompt") || strings.Contains(text, "flow-key") {
		t.Fatalf("state leaked secret/prompt:\n%s", text)
	}

	srv2, _, _ := newFlowProxy(t, yaml)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	resp, body = doChat(t, ts2.URL, `{"model":"librewrap/free","messages":[{"role":"user","content":"again"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("after restart status=%d provider=%q attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if p1.calls.Load() != 1 {
		t.Fatalf("quota-cooled provider was called after restart: calls=%d", p1.calls.Load())
	}
	stats := getStats(t, ts2.URL)
	if cd := stats.ProviderCooldowns["p1"]; cd.Reason != quotaExhaustedReason || cd.CoolingUntil == "" || cd.RetryAfterSec < 3000 {
		t.Fatalf("provider cooldown after restart = %+v", cd)
	}
	if len(stats.Cooldowns) != 1 || stats.Cooldowns[0].Reason != quotaExhaustedReason || !stats.Cooldowns[0].Cooling {
		t.Fatalf("candidate cooldown after restart = %+v", stats.Cooldowns)
	}
	if u := stats.ProviderUsage["p1"]; u.RequestsPerDay != 1 || u.MaxRequestsPerDay != 1 {
		t.Fatalf("provider usage after restart = %+v", u)
	}
}

func TestPersistedKeyCooldownSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	t.Setenv("MULTI_K1", "key-one")
	t.Setenv("MULTI_K2", "key-two")
	var key1Calls, key2Calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer key-one":
			key1Calls.Add(1)
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case "Bearer key-two":
			key2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
server:
  state_file: %q
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p:
    base_url: %q
    api_keys: ["${MULTI_K1}", "${MULTI_K2}"]
    models:
      m: {upstream_name: "m", cost_per_1m_input: 0, cost_per_1m_output: 0}
aliases:
  a/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, statePath, upstream.URL)

	srv1, _, _ := newFlowProxy(t, yaml)
	ts1 := httptest.NewServer(srv1.Handler())
	resp, body := doChat(t, ts1.URL, `{"model":"a/free","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "2" {
		t.Fatalf("first status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	ts1.Close()
	if err := srv1.FlushState(); err != nil {
		t.Fatalf("FlushState: %v", err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"key_cooldowns"`) {
		t.Fatalf("state missing key_cooldowns:\n%s", text)
	}
	if strings.Contains(text, "key-one") || strings.Contains(text, "key-two") {
		t.Fatalf("state leaked key values:\n%s", text)
	}

	srv2, _, _ := newFlowProxy(t, yaml)
	if info := srv2.keyPoolSnapshot(srv2.currentCfg())["p"]; info.Total != 2 || info.Cooling != 1 {
		t.Fatalf("restored key pool = %+v", info)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	resp, body = doChat(t, ts2.URL, `{"model":"a/free","messages":[{"role":"user","content":"again"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Attempts") != "1" {
		t.Fatalf("after restart status=%d attempts=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Attempts"), body)
	}
	if key1Calls.Load() != 1 || key2Calls.Load() != 2 {
		t.Fatalf("key calls after restart k1=%d k2=%d", key1Calls.Load(), key2Calls.Load())
	}
	srv2.coolKey("p", 1, time.Hour)
	if !srv2.stateDirty.Load() {
		t.Fatal("coolKey must mark state dirty")
	}
}

func TestStateLoadDropsExpiredAndHandlesBadFiles(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	past := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	expired := persistedState{
		Version:      stateSchemaVersion,
		SavedAt:      past.Format(time.RFC3339),
		LoadDay:      "2000-01-01",
		ProviderLoad: map[string]int64{"p1": 9},
		ModelLoad:    map[string]map[string]int64{"p1": {"m1": 9}},
		ProviderQuota: map[string]persistedQuotaState{
			"p1": {MinuteStart: past, MinuteCount: 9, DayStart: past, DayCount: 9},
		},
		Cooldowns:         []persistedCooldown{{Provider: "p1", Model: "m1", Failures: 2, Until: past, LastStatus: 429, Reason: quotaExhaustedReason}},
		ProviderCooldowns: []persistedProviderCooldown{{Provider: "p1", Failures: 2, Until: past, LastStatus: 429, Reason: quotaExhaustedReason}},
		KeyCooldowns:      []persistedKeyCooldown{{Provider: "p", Index: 0, Until: past}},
		StreamBreaks:      map[string]map[string][]time.Time{"p1": {"m1": {past}}},
	}
	data, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	yaml := fmt.Sprintf(`
version: "1"
server:
  state_file: %q
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: "http://127.0.0.1:1"
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p1, model: m1}]
`, statePath)
	srv, _, _ := newFlowProxy(t, yaml)
	if len(srv.getHealth().snapshot()) != 0 || len(srv.getHealth().providerCooldownSnapshot()) != 0 {
		t.Fatalf("expired cooldowns restored: %+v %+v", srv.getHealth().snapshot(), srv.getHealth().providerCooldownSnapshot())
	}
	srv.quotaMu.Lock()
	load := srv.providerLoad["p1"]
	quotaLen := len(srv.quotaStates)
	srv.quotaMu.Unlock()
	srv.breakMu.Lock()
	breaks := len(srv.streamBreaks)
	srv.breakMu.Unlock()
	srv.keysMu.Lock()
	keyCool := len(srv.keyCooldown)
	srv.keysMu.Unlock()
	if load != 0 || quotaLen != 0 || breaks != 0 || keyCool != 0 {
		t.Fatalf("expired state restored: load=%d quota=%d breaks=%d keyCool=%d", load, quotaLen, breaks, keyCool)
	}

	// Corrupt JSON is ignored with a warning and never prevents startup.
	if err := os.WriteFile(statePath, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _, logBuf := newFlowProxy(t, yaml)
	if !strings.Contains(logBuf.String(), "state file ignored") || srv.getHealth() == nil {
		t.Fatalf("corrupt state log = %s", logBuf.String())
	}
	// Unsupported schema version is ignored.
	if err := os.WriteFile(statePath, []byte(`{"version": 99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, logBuf = newFlowProxy(t, yaml)
	if !strings.Contains(logBuf.String(), "unsupported version") {
		t.Fatalf("unsupported version log = %s", logBuf.String())
	}
}

func TestStatePersistenceLoopAndErrors(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "nested", "state.json")
	yaml := fmt.Sprintf(`
version: "1"
server:
  state_file: %q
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
`, statePath)
	srv, _, _ := newFlowProxy(t, yaml)
	now := time.Now()
	srv.recordAttemptLoad("p", "m", now)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := srv.StartStatePersistence(ctx, 10*time.Millisecond)
	waitFor(t, func() bool {
		raw, err := os.ReadFile(statePath)
		return err == nil && strings.Contains(string(raw), `"provider_load"`)
	})
	stop()
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("state file after stop: %v", err)
	}
	// Second flush with no new changes is skipped (force=false path) without error.
	if err := srv.flushState(false); err != nil {
		t.Fatalf("clean flush: %v", err)
	}
	// Flush failure keeps dirty state and reports an error.
	dirPath := filepath.Join(dir, "asdir")
	if err := os.MkdirAll(dirPath, 0o750); err != nil {
		t.Fatal(err)
	}
	srv.cfg.Server.StateFile = dirPath
	if err := srv.FlushState(); err == nil {
		t.Fatal("flush to directory path must fail")
	}
	if !srv.stateDirty.Load() {
		t.Fatal("failed flush must keep dirty flag")
	}
	// Empty StateFile makes persistence a no-op.
	empty, _, _ := newFlowProxy(t, strings.Replace(yaml, fmt.Sprintf("state_file: %q", statePath), "state_file: \"\"", 1))
	noop := empty.StartStatePersistence(context.Background(), time.Second)
	noop()
	if err := empty.FlushState(); err != nil {
		t.Fatalf("empty state flush: %v", err)
	}
}

func TestReloadRejectsStateFileChange(t *testing.T) {
	srv, _, _ := newFlowProxy(t, `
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
`)
	cfg := srv.currentCfg()
	changed := *cfg
	changed.Server = cfg.Server
	changed.Server.StateFile = filepath.Join(t.TempDir(), "other.json")
	if err := srv.Reload(&changed); err == nil || !strings.Contains(err.Error(), "state_file") {
		t.Fatalf("reload state_file change = %v", err)
	}
}
