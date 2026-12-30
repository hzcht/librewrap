package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/doctor"
)

type cmdFailWriter struct{}

func (cmdFailWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestParseSubcommandFlags(t *testing.T) {
	cases := []struct {
		args []string
		want cliOptions
	}{
		{
			[]string{"doctor", "--config", "d.yaml", "--env-file", ".env", "--json"},
			cliOptions{command: "doctor", configPath: "d.yaml", envPath: ".env", doctorJSON: true},
		},
		{
			[]string{"opencode-config", "--config", "o.yaml"},
			cliOptions{command: "opencode-config", configPath: "o.yaml"},
		},
		{
			[]string{"stop", "--config", "s.yaml", "--pid-file", "p.pid", "--force"},
			cliOptions{command: "stop", configPath: "s.yaml", pidFile: "p.pid", force: true},
		},
		{
			[]string{"restart", "--config", "r.yaml", "--env-file", "e.env", "--pid-file", "p.pid", "--log-file", "l.log", "--force"},
			cliOptions{command: "restart", configPath: "r.yaml", envPath: "e.env", pidFile: "p.pid", logFile: "l.log", force: true},
		},
		{
			[]string{"--config", "c.yaml", "--pid-file", "x.pid", "--dry-run"},
			cliOptions{configPath: "c.yaml", pidFile: "x.pid", dryRun: true},
		},
		{
			[]string{"probe", "--config", "p.yaml", "--tools", "--stream", "--json"},
			cliOptions{command: "probe", configPath: "p.yaml", probeTools: true, probeStream: true, probeJSON: true},
		},
	}
	for _, tc := range cases {
		got, err := parseFlags(tc.args)
		if err != nil {
			t.Fatalf("parseFlags(%v): %v", tc.args, err)
		}
		if got != tc.want {
			t.Fatalf("parseFlags(%v) = %+v, want %+v", tc.args, got, tc.want)
		}
	}
	for _, bad := range []string{"doctor", "opencode-config", "stop", "restart"} {
		if _, err := parseFlags([]string{bad, "--unknown"}); err == nil {
			t.Fatalf("%s unknown flag must fail", bad)
		}
	}
}

func opencodeConfigYAML(listen, apiKeyLine string) string {
	return `
version: "1"
server:
  listen: "` + listen + `"
` + apiKeyLine + `
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${CMD_OC_KEY}"
    models:
      m1:
        upstream_name: "up1"
        context_window: 128000
        max_output_tokens: 4096
      m2:
        upstream_name: "up2"
        context_window: 64000
        max_output_tokens: 8192
        supports_tools: false
      m3:
        upstream_name: "up3"
        supports_tools: false
      paid:
        upstream_name: "up-paid"
        cost_per_1m_input: 1
        cost_per_1m_output: 2
        context_window: 1000000
        max_output_tokens: 16384
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool:
      - {provider: p, model: m1}
      - {provider: p, model: m2}
  librewrap/notools:
    type: pool
    sticky: {enabled: false}
    pool:
      - {provider: p, model: m3}
  librewrap/bare:
    type: pool
    sticky: {enabled: false}
    pool:
      - {provider: p, model: m2}
  librewrap/premium:
    type: direct
    provider: p
    model: paid
    budget_guard_enforced: true
  plain:
    type: pool
    sticky: {enabled: false}
    pool:
      - {provider: p, model: m1}
`
}

func TestOpencodeConfigCommand(t *testing.T) {
	t.Setenv("CMD_OC_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, opencodeConfigYAML("0.0.0.0:18080", ""))
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"opencode-config", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("opencode-config: %v", err)
	}
	var provider ocProvider
	if err := json.Unmarshal(out.Bytes(), &provider); err != nil {
		t.Fatalf("decode output: %v\n%s", err, out.String())
	}
	if provider.Settings.BaseURL != "http://127.0.0.1:18080/v1" || provider.Settings.APIKey != "librewrap-local" {
		t.Fatalf("settings = %+v", provider.Settings)
	}
	free := provider.Models["free"]
	if free.ModelID != "librewrap/free" || !free.Capabilities.Tools || free.Limit == nil || free.Limit.Context != 64000 || free.Limit.Output != 4096 {
		t.Fatalf("free model = %+v", free)
	}
	if noTools := provider.Models["notools"]; noTools.Capabilities.Tools || noTools.Limit != nil {
		t.Fatalf("notools model = %+v", noTools)
	}
	if premium := provider.Models["premium"]; !premium.Capabilities.Tools || premium.Limit == nil || premium.Limit.Context != 1000000 || premium.Limit.Output != 16384 {
		t.Fatalf("premium model = %+v", premium)
	}
	if _, ok := provider.Models["plain"]; !ok {
		t.Fatalf("plain alias missing: %+v", provider.Models)
	}

	writeFile(t, cfgPath, opencodeConfigYAML("127.0.0.1:18080", `  api_key: "${CMD_OC_KEY}"`))
	out.Reset()
	if err := runWithOutput([]string{"opencode-config", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("opencode-config with api key: %v", err)
	}
	if !strings.Contains(out.String(), `"{env:LIBREWRAP_API_KEY}"`) || strings.Contains(out.String(), "dummy-secret") {
		t.Fatalf("api key leak or missing env ref:\n%s", out.String())
	}
	if err := writeOpencodeConfig(cmdFailWriter{}, mustLoadConfig(t, cfgPath)); err == nil {
		t.Fatal("writeOpencodeConfig must propagate writer error")
	}
	if err := runWithOutput([]string{"opencode-config", "--config", filepath.Join(dir, "missing.yaml")}, &out, &errBuf); err == nil {
		t.Fatal("missing config must fail")
	}
}

func mustLoadConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	return cfg
}

func TestAliasHelpersEdgeCases(t *testing.T) {
	if ctxLen, maxOut := configAliasLimits(nil, nil); ctxLen != 0 || maxOut != 0 {
		t.Fatal("nil alias limits must be zero")
	}
	if !configAliasSupportsTools(nil, nil) {
		t.Fatal("nil alias must report tools supported")
	}
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": {Models: map[string]*config.Model{"m": {ContextWindow: 100, MaxOutputTokens: 10}}},
	}}
	directMissing := &config.Alias{Type: "direct", Provider: "missing", Model: "m"}
	if ctxLen, maxOut := configAliasLimits(cfg, directMissing); ctxLen != 0 || maxOut != 0 {
		t.Fatalf("missing direct limits = %d/%d", ctxLen, maxOut)
	}
	if !configAliasSupportsTools(cfg, directMissing) {
		t.Fatal("missing direct model must default to tools supported")
	}
	direct := &config.Alias{Type: "direct", Provider: "p", Model: "m", ContextWindow: 500, MaxOutputTokens: 50}
	if ctxLen, maxOut := configAliasLimits(cfg, direct); ctxLen != 500 || maxOut != 50 {
		t.Fatalf("override limits = %d/%d", ctxLen, maxOut)
	}
	if !configAliasSupportsTools(cfg, direct) {
		t.Fatal("direct model tools should default true")
	}
	pool := &config.Alias{Type: "pool", Pool: []config.PoolEntry{
		{Provider: "missing", Model: "m"},
		{Provider: "p", Model: "missing"},
		{Provider: "p", Model: "m"},
	}}
	if ctxLen, maxOut := configAliasLimits(cfg, pool); ctxLen != 100 || maxOut != 10 {
		t.Fatalf("pool limits = %d/%d", ctxLen, maxOut)
	}
	if !configAliasSupportsTools(cfg, pool) {
		t.Fatal("pool with default-true model must support tools")
	}
	falseVal := false
	cfg.Providers["p"].Models["m"].SupportsTools = &falseVal
	if configAliasSupportsTools(cfg, pool) {
		t.Fatal("pool with tools-disabled models must report false")
	}
}

func TestDoctorCommandAndRunWithOutput(t *testing.T) {
	t.Setenv("CMD_DOC_KEY", "k")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, `
version: "1"
server:
  listen: "`+freeAddr(t)+`"
providers:
  p:
    base_url: "`+upstream.URL+`"
    api_key: "${CMD_DOC_KEY}"
    models:
      m: {upstream_name: "u"}
aliases:
  a:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`)
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"doctor", "--config", cfgPath, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("doctor json: %v", err)
	}
	var rep doctor.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("doctor json decode: %v\n%s", err, out.String())
	}
	if !rep.ConfigOK || len(rep.Providers) != 1 || !rep.Providers[0].OK || rep.Server.Reachable {
		t.Fatalf("doctor report = %+v", rep)
	}
	out.Reset()
	if err := runWithOutput([]string{"doctor", "--config", cfgPath}, &out, &errBuf); err != nil {
		t.Fatalf("doctor text: %v", err)
	}
	if !strings.Contains(out.String(), "config: OK") || !strings.Contains(out.String(), "summary:") {
		t.Fatalf("doctor text output:\n%s", out.String())
	}
	out.Reset()
	if err := runWithOutput([]string{"doctor", "--config", filepath.Join(dir, "missing.yaml")}, &out, &errBuf); err != nil {
		t.Fatalf("doctor missing config: %v", err)
	}
	if !strings.Contains(out.String(), "config: FAILED") {
		t.Fatalf("doctor missing config output:\n%s", out.String())
	}
	if err := runWithOutput([]string{"--unknown"}, &out, &errBuf); err == nil {
		t.Fatal("unknown flag must fail")
	}
}

func TestLoadConfigFreshAndRuntime(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, testConfig)
	envPath := filepath.Join(dir, ".env")
	writeFile(t, envPath, "LIBREWRAP_TEST_TOKEN=fromfile\n")
	t.Setenv("LIBREWRAP_TEST_TOKEN", "fromenv")

	fresh, err := loadConfigFresh(cfgPath, envPath)
	if err != nil {
		t.Fatalf("loadConfigFresh: %v", err)
	}
	if fresh.Providers["p"].APIKey != "fromfile" {
		t.Fatal("fresh .env value must win on reload")
	}
	rt, err := loadRuntimeConfig(cliOptions{configPath: cfgPath, envPath: envPath})
	if err != nil {
		t.Fatalf("loadRuntimeConfig: %v", err)
	}
	if rt.Providers["p"].APIKey != "fromenv" {
		t.Fatal("existing process env must win on startup")
	}
	if _, err := loadConfigFresh(cfgPath, filepath.Join(dir, "missing.env")); err == nil {
		t.Fatal("missing env file must fail")
	}
	if _, err := loadConfigFresh(filepath.Join(dir, "missing.yaml"), envPath); err == nil {
		t.Fatal("missing config must fail")
	}
	if _, err := loadRuntimeConfig(cliOptions{configPath: cfgPath, envPath: filepath.Join(dir, "missing.env")}); err == nil {
		t.Fatal("loadRuntimeConfig missing env must fail")
	}
	if _, err := loadRuntimeConfig(cliOptions{configPath: filepath.Join(dir, "missing.yaml")}); err == nil {
		t.Fatal("loadRuntimeConfig missing config must fail")
	}
	freshDefault, err := loadConfigFresh(cfgPath, "")
	if err != nil || freshDefault.Providers["p"].APIKey != "fromenv" {
		t.Fatalf("loadConfigFresh without env file: cfg=%+v err=%v", freshDefault, err)
	}
}

func TestPIDFileHelpers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "librewrap.pid")
	if err := writePIDFile(path, 4242); err != nil {
		t.Fatalf("writePIDFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "4242" {
		t.Fatalf("pid content = %q err=%v", data, err)
	}
	removePIDFile(path, 9999, nil)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removePIDFile with wrong pid must keep the file")
	}
	removePIDFile(path, 4242, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("removePIDFile with matching pid must remove the file")
	}
	removePIDFile(path, 4242, nil)
	if err := writePIDFile(dir, 1); err == nil {
		t.Fatal("writePIDFile to a directory path must fail")
	}
	pid, err := readPIDFile(path)
	if err == nil || pid != 0 {
		t.Fatalf("readPIDFile missing = %d, %v", pid, err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Fatal("unexpected pid file")
	}
	bad := filepath.Join(dir, "bad.pid")
	writeFile(t, bad, "not-a-pid")
	if _, err := readPIDFile(bad); err == nil {
		t.Fatal("readPIDFile invalid content must fail")
	}
}
