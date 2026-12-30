package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func routeTestYAML(paidDaily float64) string {
	return `
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
  budgets:
    cheap:
      daily_limit: ` + formatFloat(paidDaily) + `
      monthly_limit: 100
      hard_stop: true
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${ROUTE_KEY}"
    models:
      free:
        upstream_name: "free"
      paid:
        upstream_name: "paid"
        cost_per_1m_input: 1
        cost_per_1m_output: 2
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: free}]
  librewrap/cheap:
    type: pool
    budget: "cheap"
    budget_guard_enforced: true
    sticky: {enabled: false}
    pool: [{provider: p, model: paid}]
  librewrap/auto:
    type: ladder
    tiers: ["librewrap/free", "librewrap/cheap"]
    sticky: {enabled: false}
`
}

func formatFloat(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRouteCommandPreviewAndJSON(t *testing.T) {
	t.Setenv("ROUTE_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(routeTestYAML(10)), 0o600); err != nil {
		t.Fatal(err)
	}
	reqPath := filepath.Join(dir, "request.json")
	if err := os.WriteFile(reqPath, []byte(`{"model":"librewrap/auto","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"route", "--config", cfgPath, "--file", reqPath}, &out, &errBuf); err != nil {
		t.Fatalf("route: %v", err)
	}
	text := out.String()
	for _, want := range []string{
		"librewrap/auto (auto): ok",
		"tier librewrap/free [free] -> ok",
		"selected: p/free via tier librewrap/free",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("route output missing %q:\n%s", want, text)
		}
	}
	out.Reset()
	if err := runWithOutput([]string{"route", "--json", "--config", cfgPath, "--file", reqPath}, &out, &errBuf); err != nil {
		t.Fatalf("route json: %v", err)
	}
	var preview struct {
		Alias        string `json:"alias"`
		Status       string `json:"status"`
		SelectedTier string `json:"selected_tier"`
		Selected     *struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"selected"`
		Tiers []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"tiers"`
	}
	if err := json.Unmarshal(out.Bytes(), &preview); err != nil {
		t.Fatalf("decode route json: %v\n%s", err, out.String())
	}
	if preview.Alias != "librewrap/auto" || preview.Status != "ok" || preview.SelectedTier != "librewrap/free" || preview.Selected == nil || preview.Selected.Provider != "p" || preview.Selected.Model != "free" {
		t.Fatalf("preview = %+v", preview)
	}
	if len(preview.Tiers) != 1 || preview.Tiers[0].Name != "librewrap/free" {
		t.Fatalf("tiers = %+v", preview.Tiers)
	}
}

func TestRouteCommandBudgetDeniedAndErrors(t *testing.T) {
	t.Setenv("ROUTE_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(routeTestYAML(0.001)), 0o600); err != nil {
		t.Fatal(err)
	}
	reqPath := filepath.Join(dir, "request.json")
	if err := os.WriteFile(reqPath, []byte(`{"model":"librewrap/cheap","max_tokens":1000000,"messages":[{"role":"user","content":"hi"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"route", "--json", "--config", cfgPath, "--file", reqPath}, &out, &errBuf); err != nil {
		t.Fatalf("route denied: %v", err)
	}
	var preview struct {
		Status    string `json:"status"`
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal(out.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Status != "budget_exhausted" || preview.ErrorCode != "budget_exhausted" {
		t.Fatalf("denied preview = %+v", preview)
	}
	if err := runWithOutput([]string{"route", "--config", cfgPath}, &out, &errBuf); err == nil || !strings.Contains(err.Error(), "requires --file") {
		t.Fatalf("missing file err=%v", err)
	}
	if err := runWithOutput([]string{"route", "--config", cfgPath, "--file", filepath.Join(dir, "missing.json")}, &out, &errBuf); err == nil {
		t.Fatal("missing request file must fail")
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWithOutput([]string{"route", "--config", cfgPath, "--file", bad}, &out, &errBuf); err == nil {
		t.Fatal("invalid request JSON must fail")
	}
	unknown := filepath.Join(dir, "unknown.json")
	if err := os.WriteFile(unknown, []byte(`{"model":"nope","messages":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runWithOutput([]string{"route", "--json", "--config", cfgPath, "--file", unknown}, &out, &errBuf); err != nil {
		t.Fatalf("unknown model route: %v", err)
	}
	if !strings.Contains(out.String(), `"error_code": "model_not_found"`) {
		t.Fatalf("unknown model output = %s", out.String())
	}
}

func TestEstimateAllTiersFlag(t *testing.T) {
	t.Setenv("ROUTE_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(routeTestYAML(10)), 0o600); err != nil {
		t.Fatal(err)
	}
	reqPath := filepath.Join(dir, "request.json")
	if err := os.WriteFile(reqPath, []byte(`{"model":"librewrap/auto","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := parseFlags([]string{"estimate", "--config", cfgPath, "--file", reqPath, "--alias", "librewrap/free", "--all-tiers"})
	if err != nil || !opts.estimateAllTiers || opts.estimateAlias != "librewrap/free" {
		t.Fatalf("parseFlags estimate = %+v err=%v", opts, err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"estimate", "--config", cfgPath, "--file", reqPath, "--alias", "librewrap/free", "--all-tiers"}, &out, &errBuf); err != nil {
		t.Fatalf("estimate all tiers: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "librewrap/free:") || !strings.Contains(text, "librewrap/auto:") || !strings.Contains(text, "[tier librewrap/cheap]") {
		t.Fatalf("all-tiers output missing aliases/tiers:\n%s", text)
	}
	cfg, err := config.Parse([]byte(routeTestYAML(10)))
	if err != nil {
		t.Fatalf("routeTestYAML invalid: %v", err)
	}
	if len(cfg.Aliases) != 3 {
		t.Fatalf("aliases = %v", cfg.AliasNames())
	}
}
