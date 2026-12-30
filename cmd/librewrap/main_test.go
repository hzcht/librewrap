package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/probe"
)

const testConfig = `
version: "1"
server:
  listen: "127.0.0.1:18081"
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${LIBREWRAP_TEST_TOKEN}"
    models:
      m:
        upstream_name: "up"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
aliases:
  a/one:
    type: pool
    sticky:
      enabled: false
    pool:
      - provider: p
        model: m
`

func writeTestConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseFlags(t *testing.T) {
	opts, err := parseFlags([]string{"--config", "c.yaml", "--dry-run", "--env-file", ".env"})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if opts.configPath != "c.yaml" || !opts.dryRun || opts.envPath != ".env" || opts.stats {
		t.Fatalf("opts = %+v", opts)
	}
	if _, err := parseFlags([]string{"--unknown"}); err == nil {
		t.Fatal("unknown flag must fail")
	}
	probe, err := parseFlags([]string{"probe", "--config", "p.yaml", "--env-file", ".env", "--json"})
	if err != nil {
		t.Fatalf("probe parseFlags: %v", err)
	}
	if probe.command != "probe" || probe.configPath != "p.yaml" || probe.envPath != ".env" || !probe.probeJSON {
		t.Fatalf("probe opts = %+v", probe)
	}
	if _, err := parseFlags([]string{"probe", "--unknown"}); err == nil {
		t.Fatal("unknown probe flag must fail")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestRunProbeOutput(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": {
			BaseURL: upstream.URL, APIKey: "k", TimeoutSec: 2,
			Models: map[string]*config.Model{
				"free": {UpstreamName: "up-free"},
				"paid": {UpstreamName: "up-paid", CostPer1MInput: 1},
			},
		},
	}}
	var jsonBuf bytes.Buffer
	if err := runProbeWithOptions(context.Background(), cfg, probe.Options{}, true, &jsonBuf); err != nil {
		t.Fatalf("runProbeWithOptions json: %v", err)
	}
	if !strings.Contains(jsonBuf.String(), `"status": "ok"`) || !strings.Contains(jsonBuf.String(), `"status": "skipped"`) {
		t.Fatalf("json output = %s", jsonBuf.String())
	}
	var table bytes.Buffer
	if err := runProbeWithOptions(context.Background(), cfg, probe.Options{}, false, &table); err != nil {
		t.Fatalf("runProbeWithOptions table: %v", err)
	}
	if !strings.Contains(table.String(), "summary: ok=1 error=0 skipped=1") {
		t.Fatalf("table output = %s", table.String())
	}
	if err := runProbeWithOptions(context.Background(), cfg, probe.Options{}, true, failingWriter{}); err == nil {
		t.Fatal("runProbeWithOptions must propagate writer errors")
	}
}

func TestRunProbeCommand(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	t.Setenv("LIBREWRAP_TEST_TOKEN", "tok")
	cfg := strings.Replace(testConfig, "https://example.invalid/v1", upstream.URL, 1)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"probe", "--config", cfgPath, "--json"}); err != nil {
		t.Fatalf("probe command: %v", err)
	}
}

func TestRunDryRunAndStats(t *testing.T) {
	cfgPath := writeTestConfig(t)
	t.Setenv("LIBREWRAP_TEST_TOKEN", "tok")
	if err := run([]string{"--config", cfgPath, "--dry-run"}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if err := run([]string{"--config", cfgPath, "--stats"}); err != nil {
		t.Fatalf("stats: %v", err)
	}
}

func TestRunWithEnvFile(t *testing.T) {
	cfgPath := writeTestConfig(t)
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, []byte("LIBREWRAP_TEST_TOKEN=fromfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIBREWRAP_TEST_TOKEN", "")
	if err := os.Unsetenv("LIBREWRAP_TEST_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--config", cfgPath, "--env-file", envPath, "--dry-run"}); err != nil {
		t.Fatalf("dry-run with env-file: %v", err)
	}
}

func TestRunErrors(t *testing.T) {
	t.Setenv("LIBREWRAP_TEST_TOKEN", "tok")
	if err := run([]string{"--config", filepath.Join(t.TempDir(), "missing.yaml"), "--dry-run"}); err == nil {
		t.Fatal("missing config must fail")
	}
	cfgPath := writeTestConfig(t)
	if err := run([]string{"--config", cfgPath, "--env-file", filepath.Join(t.TempDir(), "missing.env"), "--dry-run"}); err == nil {
		t.Fatal("missing env file must fail")
	}
}

func TestServerResultAndLogger(t *testing.T) {
	if err := serverResult(http.ErrServerClosed); err != nil {
		t.Fatalf("ErrServerClosed must map to nil: %v", err)
	}
	if err := serverResult(nil); err != nil {
		t.Fatalf("nil must map to nil: %v", err)
	}
	boom := errors.New("boom")
	if err := serverResult(boom); !errors.Is(err, boom) {
		t.Fatalf("unexpected error mapping: %v", err)
	}
	for _, level := range []string{"debug", "info", "warn", "error", "other"} {
		for _, format := range []string{"json", "console"} {
			if l := newLogger(config.LoggingConfig{Level: level, Format: format}, nil); l == nil {
				t.Fatalf("logger nil for %s/%s", level, format)
			}
		}
	}
}
