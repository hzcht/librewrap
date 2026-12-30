package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func v080CLIConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("CLI_FREE_KEY", "f")
	t.Setenv("CLI_PAID_KEY", "p")
	yml := `
version: "1"
budget_guard:
  currency: RUB
  budgets:
    cheap:
      daily_limit: 30
      monthly_limit: 600
  limits: {daily: 100, monthly: 1000}
providers:
  free:
    base_url: "https://free.example/v1"
    api_key: "${CLI_FREE_KEY}"
    models:
      m: {upstream_name: m}
  paid:
    base_url: "https://paid.example/v1"
    api_key: "${CLI_PAID_KEY}"
    currency: RUB
    models:
      flash:
        upstream_name: flash
        cost_per_1m_input: 100
        cost_per_1m_output: 200
        max_output_tokens: 1000
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: free, model: m}]
  librewrap/cheap:
    type: pool
    budget: cheap
    sticky: {enabled: false}
    reserve_max_output_tokens: 1000
    pool: [{provider: paid, model: flash}]
  librewrap/auto:
    type: ladder
    tiers: ["librewrap/free", "librewrap/cheap"]
    sticky: {enabled: false}
`
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

func TestV080EstimateCommand(t *testing.T) {
	cfg := v080CLIConfig(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "request.json")
	body := `{"model":"librewrap/auto","max_tokens":321,"messages":[{"role":"user","content":"hi"}]}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runEstimateWithOptions(&out, cfg, file, "librewrap/auto", false); err != nil {
		t.Fatalf("runEstimate: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"librewrap/auto:",
		"tier librewrap/free",
		"tier librewrap/cheap",
		"paid/flash max_output=321 cost=0.0664 RUB",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("estimate output missing %q:\n%s", want, got)
		}
	}
	out.Reset()
	if err := runEstimateWithOptions(&out, cfg, file, "librewrap/free", false); err != nil {
		t.Fatalf("estimate alias: %v", err)
	}
	if !strings.Contains(out.String(), "free/m max_output=") || !strings.Contains(out.String(), "cost=0.0000") {
		t.Fatalf("free estimate output:\n%s", out.String())
	}
	bomFile := filepath.Join(dir, "request-bom.json")
	if err := os.WriteFile(bomFile, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runEstimateWithOptions(&out, cfg, bomFile, "librewrap/auto", false); err != nil || !strings.Contains(out.String(), "paid/flash") {
		t.Fatalf("BOM request file failed: err=%v out=%s", err, out.String())
	}
	if err := runEstimateWithOptions(&out, cfg, "", "", false); err == nil {
		t.Fatal("missing --file must fail")
	}
	if err := runEstimateWithOptions(&out, cfg, file, "missing", false); err == nil {
		t.Fatal("unknown alias must fail")
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runEstimateWithOptions(&out, cfg, bad, "", false); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestV080QuotasAndSavingsCommands(t *testing.T) {
	statsBody := `{
  "provider_usage": {
    "paid": {"requests_per_minute": 2, "max_requests_per_minute": 10, "requests_per_day": 5, "max_requests_per_day": 100, "day_resets_in_sec": 3600}
  },
  "provider_cooldowns": {
    "free": {"reason": "quota_exhausted", "cooling_until": "2026-12-29T10:00:00Z"}
  },
  "named_budgets": {
    "cheap": {"currency": "RUB", "daily_limit": 30, "monthly_limit": 600, "spent_today": 1.5, "spent_month": 10.25, "reserved": 0.25},
    "premium": {"currency": "RUB", "daily_limit": 150, "monthly_limit": 2000, "spent_today": 0, "spent_month": 0, "reserved": 0}
  },
  "aliases": {
    "librewrap/free": {"cost": 0, "prompt_tokens": 1000000, "completion_tokens": 500000},
    "librewrap/cheap": {"cost": 1.5, "prompt_tokens": 1000, "completion_tokens": 500}
  }
}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stats" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(statsBody))
	}))
	defer ts.Close()
	cfg := v080CLIConfig(t)
	cfg.Server.Listen = strings.TrimPrefix(ts.URL, "http://")

	var out bytes.Buffer
	if err := runQuotas(&out, cfg); err != nil {
		t.Fatalf("runQuotas: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"paid               minute=2/10 day=5/100 day_reset_sec=3600",
		"cooldown free         reason=quota_exhausted until=2026-12-29T10:00:00Z",
		"budget cheap      today=1.50/30.00 month=10.25/600.00 reserved=0.25 RUB",
		"budget premium    today=0.00/150.00 month=0.00/2000.00 reserved=0.00 RUB",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("quotas output missing %q:\n%s", want, got)
		}
	}

	out.Reset()
	if err := runSavings(&out, cfg); err != nil {
		t.Fatalf("runSavings: %v", err)
	}
	got = out.String()
	// Reference cheapest paid model: 100 RUB/1M input, 200 RUB/1M output.
	// 1M input + 0.5M output -> 100 + 100 = 200 RUB saved on the free alias.
	for _, want := range []string{
		"free_tokens_in=1000000 free_tokens_out=500000 saved_RUB=200.0000",
		"total saved_RUB=200.0000",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("savings output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "librewrap/cheap") {
		t.Fatalf("paid alias must not be counted as savings:\n%s", got)
	}

	// Without named_budgets the command falls back to configured limits.
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer fallback.Close()
	cfg.Server.Listen = strings.TrimPrefix(fallback.URL, "http://")
	out.Reset()
	if err := runQuotas(&out, cfg); err != nil {
		t.Fatalf("runQuotas fallback: %v", err)
	}
	if !strings.Contains(out.String(), "no provider quota data") || !strings.Contains(out.String(), "budget cheap") {
		t.Fatalf("fallback quotas output:\n%s", out.String())
	}
}

func TestV080ServerStatsURLAndFlags(t *testing.T) {
	if got := serverStatsURL(&config.Config{Server: config.ServerConfig{Listen: "0.0.0.0:18080"}}); got != "http://127.0.0.1:18080/stats" {
		t.Fatalf("wildcard stats URL = %q", got)
	}
	if got := serverStatsURL(&config.Config{Server: config.ServerConfig{Listen: "bad"}}); got != "http://127.0.0.1:18080/stats" {
		t.Fatalf("fallback stats URL = %q", got)
	}
	opts, err := parseFlags([]string{"estimate", "--config", "c.yaml", "--file", "r.json", "--alias", "auto"})
	if err != nil || opts.command != "estimate" || opts.configPath != "c.yaml" || opts.estimateFile != "r.json" || opts.estimateAlias != "auto" {
		t.Fatalf("estimate flags = %+v err=%v", opts, err)
	}
	for _, cmd := range []string{"quotas", "savings"} {
		opts, err := parseFlags([]string{cmd, "--config", "c.yaml"})
		if err != nil || opts.command != cmd || opts.configPath != "c.yaml" {
			t.Fatalf("%s flags = %+v err=%v", cmd, opts, err)
		}
	}
	opts, err = parseFlags([]string{"serve", "--config", "c.yaml", "--dry-run", "--pid-file", "p.pid"})
	if err != nil || opts.command != "serve" || !opts.dryRun || opts.pidFile != "p.pid" {
		t.Fatalf("serve flags = %+v err=%v", opts, err)
	}
}
