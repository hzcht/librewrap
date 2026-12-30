package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestFetchHealthAndShutdownHelpers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"librewrap","version":"v","started_at":"2026-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/admin/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":"shutting_down"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	listen := strings.TrimPrefix(ts.URL, "http://")

	ctx := context.Background()
	h, err := fetchHealth(ctx, listen)
	if err != nil || h.Service != "librewrap" || h.Version != "v" {
		t.Fatalf("fetchHealth = %+v, %v", h, err)
	}
	if _, err := fetchHealth(ctx, "bad\nhost:1"); err == nil {
		t.Fatal("fetchHealth with invalid URL must fail")
	}
	if err := requestShutdown(ctx, listen, "s3cret"); err != nil {
		t.Fatalf("requestShutdown: %v", err)
	}
	if err := requestShutdown(ctx, listen, "wrong"); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("requestShutdown unauthorized = %v", err)
	}
	if err := requestShutdown(ctx, listen, ""); err == nil {
		t.Fatal("requestShutdown without key must fail")
	}

	errMux := http.NewServeMux()
	errMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	errSrv := httptest.NewServer(errMux)
	defer errSrv.Close()
	if _, err := fetchHealth(ctx, strings.TrimPrefix(errSrv.URL, "http://")); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("fetchHealth non-200 = %v", err)
	}
	jsonMux := http.NewServeMux()
	jsonMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	})
	jsonSrv := httptest.NewServer(jsonMux)
	defer jsonSrv.Close()
	if _, err := fetchHealth(ctx, strings.TrimPrefix(jsonSrv.URL, "http://")); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("fetchHealth bad JSON = %v", err)
	}
	closed := freeAddr(t)
	if waitHealthy(closed, 80*time.Millisecond) {
		t.Fatal("waitHealthy on closed port must return false")
	}
	if !waitHealthy(listen, time.Second) {
		t.Fatal("waitHealthy on live server must return true")
	}
	if waitUnhealthy(listen, 80*time.Millisecond) {
		t.Fatal("waitUnhealthy on live server must return false")
	}
	if !waitUnhealthy(closed, 80*time.Millisecond) {
		t.Fatal("waitUnhealthy on closed port must return true")
	}
}

func startFakeGateway(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"librewrap","version":"test","started_at":"2026-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/admin/shutdown", handler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return strings.TrimPrefix(ts.URL, "http://")
}

func TestStopWithConfigGraceful(t *testing.T) {
	var ts *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","service":"librewrap","version":"test","started_at":"2026-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/admin/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer stop-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":"shutting_down"}`))
		go ts.Close()
	})
	ts = httptest.NewServer(mux)
	listen := strings.TrimPrefix(ts.URL, "http://")
	pidPath := filepath.Join(t.TempDir(), "librewrap.pid")
	writeFile(t, pidPath, "12345")
	cfg := &config.Config{Server: config.ServerConfig{Listen: listen, APIKey: "stop-key", PIDFile: pidPath}}
	var out bytes.Buffer
	if err := stopWithConfig(cfg, pidPath, false, &out); err != nil {
		t.Fatalf("stopWithConfig: %v", err)
	}
	if !strings.Contains(out.String(), "stopped") {
		t.Fatalf("out = %s", out.String())
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatal("stop must remove pid file")
	}

	failingListen := startFakeGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	cfgListen := &config.Config{Server: config.ServerConfig{Listen: failingListen}}
	out.Reset()
	if err := stopWithConfig(cfgListen, "", false, &out); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("shutdown failure = %v", err)
	}
}

func TestStopLegacyAndStale(t *testing.T) {
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer legacy.Close()
	legacyAddr := strings.TrimPrefix(legacy.URL, "http://")
	cfg := &config.Config{Server: config.ServerConfig{Listen: legacyAddr}}
	var out bytes.Buffer
	if err := stopWithConfig(cfg, filepath.Join(t.TempDir(), "none.pid"), false, &out); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("legacy without force = %v", err)
	}
	if err := stopWithConfig(cfg, filepath.Join(t.TempDir(), "none.pid"), true, &out); !errors.Is(err, errNoPIDFile) {
		t.Fatalf("legacy force without pid file = %v", err)
	}

	// Unreachable service with a stale pid file.
	pidPath := filepath.Join(t.TempDir(), "librewrap.pid")
	writeFile(t, pidPath, "777")
	closed := &config.Config{Server: config.ServerConfig{Listen: freeAddr(t)}}
	out.Reset()
	if err := stopWithConfig(closed, pidPath, false, &out); err != nil {
		t.Fatalf("stale stop: %v", err)
	}
	if !strings.Contains(out.String(), "removed stale pid file") {
		t.Fatalf("stale out = %s", out.String())
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatal("stale pid file must be removed")
	}
	out.Reset()
	if err := stopWithConfig(closed, pidPath, false, &out); err != nil || !strings.Contains(out.String(), "not running") {
		t.Fatalf("not running = %v %s", err, out.String())
	}
	if err := stopWithConfig(closed, "", true, &out); err != nil || !strings.Contains(out.String(), "not running") {
		t.Fatalf("force without pid path = %v %s", err, out.String())
	}
}

func TestStopForceKillsPID(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperSleeper", "--")
	cmd.Env = append(os.Environ(), "GO_WANT_SLEEPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	pidPath := filepath.Join(t.TempDir(), "librewrap.pid")
	if err := writePIDFile(pidPath, cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer legacy.Close()
	cfg := &config.Config{Server: config.ServerConfig{Listen: strings.TrimPrefix(legacy.URL, "http://")}}
	var out bytes.Buffer
	if err := stopWithConfig(cfg, pidPath, true, &out); err != nil {
		t.Fatalf("force stop: %v", err)
	}
	if !strings.Contains(out.String(), "killed pid") {
		t.Fatalf("out = %s", out.String())
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatal("pid file must be removed after kill")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		_ = waitErr
	case <-time.After(5 * time.Second):
		t.Fatal("killed process did not exit")
	}
}

func runtimeYAML(listen, pidPath string) string {
	return `
version: "1"
server:
  listen: "` + listen + `"
  pid_file: "` + filepath.ToSlash(pidPath) + `"
budget_guard:
  currency: RUB
  limits: {daily: 0, monthly: 0}
  storage_path: "` + filepath.ToSlash(filepath.Join(filepath.Dir(pidPath), "usage.json")) + `"
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${CMD_RUNTIME_KEY}"
    models:
      m: {upstream_name: "u"}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
}

func TestStopAndRestartCommands(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "run", "librewrap.pid")
	cfgPath := filepath.Join(dir, "config.yaml")

	// stop command when no service is listening.
	writeFile(t, cfgPath, runtimeYAML(freeAddr(t), pidPath))
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"stop", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("stop command: %v", err)
	}
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("stop output = %s", out.String())
	}

	// restart command with helper process.
	listen := freeAddr(t)
	writeFile(t, cfgPath, runtimeYAML(listen, pidPath))
	t.Setenv("GO_WANT_HELPER_PROCESS", "1")
	logPath := filepath.Join(dir, "logs", "librewrap.log")
	out.Reset()
	if err := runWithOutput([]string{"restart", "--config", cfgPath, "--log-file", logPath}, &out, &errBuf); err != nil {
		t.Fatalf("restart command: %v", err)
	}
	if !strings.Contains(out.String(), "restarted pid=") {
		t.Fatalf("restart output = %s", out.String())
	}
	pidData, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("pid file after restart: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid content = %q", pidData)
	}
	t.Cleanup(func() {
		if proc, findErr := os.FindProcess(pid); findErr == nil {
			_ = proc.Kill()
		}
		_ = os.Remove(pidPath)
	})
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("log file missing: %v", err)
	}
	h, err := fetchHealth(context.Background(), listen)
	if err != nil || h.Service != "librewrap" {
		t.Fatalf("helper health = %+v, %v", h, err)
	}

	// restart failure path: helper cannot start with an invalid config path.
	oldWait := restartWaitDuration
	restartWaitDuration = 150 * time.Millisecond
	t.Cleanup(func() { restartWaitDuration = oldWait })
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// Stop the helper first so its port is free for the failure test.
	if err := stopWithConfig(cfg, pidPath, false, &out); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	out.Reset()
	if err := restartWithConfig(cfg, cliOptions{configPath: filepath.Join(dir, "missing.yaml")}, pidPath, &out); err == nil || !strings.Contains(err.Error(), "did not become healthy") {
		t.Fatalf("restart failure = %v", err)
	}
}

func TestLaunchDetachedError(t *testing.T) {
	if _, err := launchDetached(filepath.Join(t.TempDir(), "missing-exe"), nil, filepath.Join(t.TempDir(), "x.log")); err == nil {
		t.Fatal("launchDetached missing exe must fail")
	}
	if _, err := launchDetached(os.Args[0], nil, t.TempDir()); err == nil {
		t.Fatal("launchDetached with directory log path must fail")
	}
}

func TestFileModSignature(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, "a")
	envPath := filepath.Join(dir, ".env")
	writeFile(t, envPath, "K=v")
	sig := fileModSignature(cfgPath, envPath)
	if sig == "" || !strings.Contains(sig, envPath) {
		t.Fatalf("signature = %q", sig)
	}
	missing := fileModSignature(filepath.Join(dir, "missing.yaml"), filepath.Join(dir, "missing.env"))
	if !strings.Contains(missing, "missing") {
		t.Fatalf("missing signature = %q", missing)
	}
	if _, _, err := net.SplitHostPort(localAddr("127.0.0.1:80")); err != nil {
		t.Fatalf("localAddr unexpectedly invalid: %v", err)
	}
	if localAddr("nohost") != "nohost" || localAddr("0.0.0.0:8080") != "127.0.0.1:8080" {
		t.Fatalf("localAddr = %q/%q", localAddr("nohost"), localAddr("0.0.0.0:8080"))
	}
}
