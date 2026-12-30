package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/proxy"
)

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func httpGetBody(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url) // #nosec G107 -- local test URL
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func httpPost(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", nil) // #nosec G107 -- local test URL
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestServeReloadShutdown(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	listen := freeAddr(t)
	pidPath := filepath.Join(dir, "librewrap.pid")
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, runtimeYAML(listen, pidPath))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: cfg.BudgetGuard.Currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf lockedBuffer
	logger := newLogger(cfg.Logging, &logBuf)
	resCh := make(chan error, 1)
	go func() {
		resCh <- serve(cfg, guard, logger, cliOptions{configPath: cfgPath}, &bytes.Buffer{})
	}()
	waitUntil(t, 3*time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		h, err := fetchHealth(ctx, listen)
		return err == nil && h.Service == "librewrap"
	})
	code, body := httpGetBody(t, "http://"+listen+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"service":"librewrap"`) || !strings.Contains(body, `"version":"`+buildVersion+`"`) {
		t.Fatalf("healthz = %d %s", code, body)
	}
	pidData, err := os.ReadFile(pidPath)
	if err != nil || strings.TrimSpace(string(pidData)) == "" {
		t.Fatalf("pid file = %q, %v", pidData, err)
	}
	code, body = httpGetBody(t, "http://"+listen+"/v1/models")
	if code != http.StatusOK || !strings.Contains(body, "a/one") {
		t.Fatalf("models = %d %s", code, body)
	}
	code, body = httpPost(t, "http://"+listen+"/admin/reload")
	if code != http.StatusOK || !strings.Contains(body, `"config_loaded_at"`) {
		t.Fatalf("reload = %d %s", code, body)
	}
	writeFile(t, cfgPath, runtimeYAML(listen, pidPath)+`
  a/two:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`)
	code, body = httpPost(t, "http://"+listen+"/admin/reload")
	if code != http.StatusOK {
		t.Fatalf("reload after edit = %d %s", code, body)
	}
	code, body = httpGetBody(t, "http://"+listen+"/v1/models")
	if code != http.StatusOK || !strings.Contains(body, "a/two") {
		t.Fatalf("models after reload = %d %s", code, body)
	}
	code, body = httpPost(t, "http://"+listen+"/admin/shutdown")
	if code != http.StatusOK || !strings.Contains(body, "shutting_down") {
		t.Fatalf("shutdown = %d %s", code, body)
	}
	select {
	case err := <-resCh:
		if err != nil {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not shut down")
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatal("pid file must be removed on shutdown")
	}
}

func TestServeFlushesStateOnShutdown(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	listen := freeAddr(t)
	pidPath := filepath.Join(dir, "librewrap.pid")
	statePath := filepath.Join(dir, "state", "librewrap.state.json")
	cfgPath := filepath.Join(dir, "config.yaml")
	yaml := strings.Replace(runtimeYAML(listen, pidPath), "server:\n", "server:\n  state_file: \""+filepath.ToSlash(statePath)+"\"\n", 1)
	writeFile(t, cfgPath, yaml)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: cfg.BudgetGuard.Currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	resCh := make(chan error, 1)
	go func() {
		resCh <- serve(cfg, guard, newLogger(cfg.Logging, &bytes.Buffer{}), cliOptions{configPath: cfgPath}, &bytes.Buffer{})
	}()
	waitUntil(t, 3*time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		h, err := fetchHealth(ctx, listen)
		return err == nil && h.Service == "librewrap"
	})
	code, body := httpPost(t, "http://"+listen+"/admin/shutdown")
	if code != http.StatusOK || !strings.Contains(body, "shutting_down") {
		t.Fatalf("shutdown = %d %s", code, body)
	}
	select {
	case err := <-resCh:
		if err != nil {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not shut down")
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state file after shutdown: %v", err)
	}
	if !strings.Contains(string(raw), `"version": 1`) || !strings.Contains(string(raw), `"saved_at"`) {
		t.Fatalf("state file content = %s", raw)
	}
}

func TestServeListenError(t *testing.T) {
	// Invalid port: fails deterministically on every OS (Go 1.27 Linux may
	// allow a second bind on a busy port via SO_REUSEPORT).
	dir := t.TempDir()
	cfg := &config.Config{
		Server:    config.ServerConfig{Listen: "127.0.0.1:99999"},
		Providers: map[string]*config.Provider{},
		Aliases:   map[string]*config.Alias{},
		Logging:   config.LoggingConfig{Level: "error", Format: "json"},
	}
	guard, err := budget.New(budget.Options{StoragePath: filepath.Join(dir, "usage.json"), Currency: "RUB"})
	if err != nil {
		t.Fatal(err)
	}
	err = serve(cfg, guard, newLogger(cfg.Logging, &bytes.Buffer{}), cliOptions{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("serve on invalid listen address = %v", err)
	}
}

func TestWatchConfigReload(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "librewrap.pid")
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, runtimeYAML("127.0.0.1:18099", pidPath))
	envPath := filepath.Join(dir, ".env")
	writeFile(t, envPath, "CMD_RUNTIME_KEY=from-file\n")
	cfg, err := loadConfigFresh(cfgPath, envPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: cfg.BudgetGuard.Currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf lockedBuffer
	logger := newLogger(cfg.Logging, &logBuf)
	srv := proxy.New(cfg, guard, logger)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchConfigInterval(ctx, cfgPath, envPath, srv, logger, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // let the watcher capture its baseline signature

	// Invalid edit is rejected and old config stays active.
	writeFile(t, cfgPath, strings.Replace(runtimeYAML("127.0.0.1:18099", pidPath), `api_key: "${CMD_RUNTIME_KEY}"`, `api_key: "literal-key"`, 1))
	waitUntil(t, 3*time.Second, func() bool {
		return strings.Contains(logBuf.String(), "config reload rejected")
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	code, body := httpGetBody(t, ts.URL+"/v1/models")
	if code != http.StatusOK || strings.Contains(body, "a/two") {
		t.Fatalf("models after rejected reload = %d %s", code, body)
	}

	// Valid edit adds an alias and reloads.
	valid := runtimeYAML("127.0.0.1:18099", pidPath) + `
  a/two:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	writeFile(t, cfgPath, valid)
	waitUntil(t, 3*time.Second, func() bool {
		_, b := httpGetBody(t, ts.URL+"/v1/models")
		return strings.Contains(b, "a/two")
	})
	if !strings.Contains(logBuf.String(), "config reloaded") {
		t.Fatalf("log missing reload: %s", logBuf.String())
	}

	// Env file change triggers another reload.
	writeFile(t, envPath, "CMD_RUNTIME_KEY=other-file\n")
	waitUntil(t, 3*time.Second, func() bool {
		return strings.Count(logBuf.String(), "config reloaded") >= 2
	})
	cancel()
	watchConfig(ctx, cfgPath, envPath, srv, logger)
}

func TestReloadRejectsRestartOnlyFields(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "librewrap.pid")
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, runtimeYAML("127.0.0.1:18099", pidPath))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: cfg.BudgetGuard.Currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := proxy.New(cfg, guard, newLogger(cfg.Logging, &bytes.Buffer{}))
	changed := *cfg
	changed.Server = cfg.Server
	changed.Server.Listen = "127.0.0.1:18100"
	if err := srv.Reload(&changed); err == nil || !strings.Contains(err.Error(), "server.listen") {
		t.Fatalf("reload listen change = %v", err)
	}
	changed2 := *cfg
	changed2.BudgetGuard = cfg.BudgetGuard
	changed2.BudgetGuard.StoragePath = filepath.Join(dir, "other.json")
	if err := srv.Reload(&changed2); err == nil || !strings.Contains(err.Error(), "storage_path") {
		t.Fatalf("reload storage change = %v", err)
	}
	if err := srv.Reload(nil); err == nil {
		t.Fatal("nil reload must fail")
	}
}

func TestRunProbeToolsStreamCommand(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"README.md\\\"}\"}}]}}]}\n"))
		_, _ = w.Write([]byte("data: [DONE]\n"))
	}))
	defer upstream.Close()
	t.Setenv("LIBREWRAP_TEST_TOKEN", "tok")
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, cfgPath, strings.Replace(testConfig, "https://example.invalid/v1", upstream.URL, 1))
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"probe", "--config", cfgPath, "--tools", "--stream", "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("probe tools stream: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "ok"`) {
		t.Fatalf("probe output = %s", out.String())
	}
	out.Reset()
	if err := runWithOutput([]string{"probe", "--config", cfgPath, "--tools", "--stream"}, &out, &errBuf); err != nil {
		t.Fatalf("probe table: %v", err)
	}
	if !strings.Contains(out.String(), "summary: ok=1 error=0 skipped=0") {
		t.Fatalf("probe table output = %s", out.String())
	}
}
