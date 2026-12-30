package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/jsonc"
)

func initOpencodeTestYAML(listen string) string {
	return `
version: "1"
server:
  listen: "` + listen + `"
providers:
  p:
    base_url: "https://example.invalid/v1"
    api_key: "${CMD_OC_KEY}"
    models:
      m1:
        upstream_name: "up1"
        context_window: 128000
        max_output_tokens: 4096
aliases:
  librewrap/auto:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m1}]
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m1}]
`
}

func TestInitOpencodeMergesJSONCAndIsIdempotent(t *testing.T) {
	t.Setenv("CMD_OC_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(initOpencodeTestYAML("127.0.0.1:18080")), 0o600); err != nil {
		t.Fatal(err)
	}
	ocPath := filepath.Join(dir, "opencode.jsonc")
	original := `{
  // keep this comment
  "$schema": "https://opencode.ai/config.json",
  "model": "redmadrouter/old", // bypass comment
  "providers": {
    // keep provider comment
    "redmadrouter": {
      "name": "RedMadRouter", // untouched
      "models": {},
    },
  },
}
`
	if err := os.WriteFile(ocPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"init", "--opencode", "--config", cfgPath, "--opencode-path", ocPath}, &out, &errBuf); err != nil {
		t.Fatalf("init --opencode: %v", err)
	}
	if !strings.Contains(out.String(), "updated ") || !strings.Contains(out.String(), "backup ") {
		t.Fatalf("init output = %q", out.String())
	}
	backups, err := filepath.Glob(ocPath + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v err=%v", backups, err)
	}
	backupData, err := os.ReadFile(backups[0])
	if err != nil || string(backupData) != original {
		t.Fatalf("backup mismatch err=%v", err)
	}
	merged, err := os.ReadFile(ocPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(merged)
	for _, want := range []string{"// keep this comment", "// keep provider comment", "// untouched", `"model": "librewrap/auto"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("merged missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "dummy-secret") {
		t.Fatalf("merged leaked config secret:\n%s", text)
	}
	var doc struct {
		Model     string         `json:"model"`
		Providers map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(jsonc.Strip(merged), &doc); err != nil {
		t.Fatalf("merged invalid JSON: %v\n%s", err, text)
	}
	if doc.Model != "librewrap/auto" {
		t.Fatalf("model = %q", doc.Model)
	}
	if _, ok := doc.Providers["redmadrouter"]; !ok {
		t.Fatalf("redmadrouter missing: %v", doc.Providers)
	}
	librewrap, _ := doc.Providers["librewrap"].(map[string]any)
	settings, _ := librewrap["settings"].(map[string]any)
	if settings["baseURL"] != "http://127.0.0.1:18080/v1" || settings["apiKey"] != "librewrap-local" {
		t.Fatalf("librewrap settings = %v", settings)
	}

	out.Reset()
	if err := runWithOutput([]string{"init", "--opencode", "--config", cfgPath, "--opencode-path", ocPath}, &out, &errBuf); err != nil {
		t.Fatalf("second init --opencode: %v", err)
	}
	if !strings.Contains(out.String(), "unchanged ") {
		t.Fatalf("second init output = %q", out.String())
	}
	backups2, _ := filepath.Glob(ocPath + ".bak-*")
	if len(backups2) != 1 {
		t.Fatalf("idempotent run created extra backup: %v", backups2)
	}
}

func TestInitOpencodeCreatesFileAndDryRun(t *testing.T) {
	t.Setenv("CMD_OC_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(initOpencodeTestYAML("0.0.0.0:18080")), 0o600); err != nil {
		t.Fatal(err)
	}
	ocPath := filepath.Join(dir, "nested", "opencode.jsonc")
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"init", "--opencode", "--dry-run", "--config", cfgPath, "--opencode-path", ocPath}, &out, &errBuf); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !strings.Contains(out.String(), `"librewrap"`) || !strings.Contains(out.String(), `"model": "librewrap/auto"`) {
		t.Fatalf("dry-run output = %s", out.String())
	}
	if _, err := os.Stat(ocPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created file: %v", err)
	}
	out.Reset()
	if err := runWithOutput([]string{"init", "--opencode", "--config", cfgPath, "--opencode-path", ocPath}, &out, &errBuf); err != nil {
		t.Fatalf("init: %v", err)
	}
	if !strings.Contains(out.String(), "created ") {
		t.Fatalf("create output = %q", out.String())
	}
	data, err := os.ReadFile(ocPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(jsonc.Strip(data), &doc); err != nil {
		t.Fatalf("created config invalid: %v\n%s", err, data)
	}
	providers, _ := doc["providers"].(map[string]any)
	librewrap, _ := providers["librewrap"].(map[string]any)
	settings, _ := librewrap["settings"].(map[string]any)
	if settings["baseURL"] != "http://127.0.0.1:18080/v1" {
		t.Fatalf("0.0.0.0 listen must map to loopback: %v", settings)
	}
	backups, _ := filepath.Glob(ocPath + ".bak-*")
	if len(backups) != 0 {
		t.Fatalf("new file should not create backup: %v", backups)
	}
}

func TestInitOpencodeErrorsAndMergeHelpers(t *testing.T) {
	t.Setenv("CMD_OC_KEY", "dummy-secret")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(initOpencodeTestYAML("127.0.0.1:18080")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runWithOutput([]string{"init", "--config", cfgPath}, &out, &errBuf); err == nil || !strings.Contains(err.Error(), "requires --opencode") {
		t.Fatalf("init without --opencode err=%v", err)
	}
	if opts, err := parseFlags([]string{"init", "--opencode", "--config", "c.yaml", "--opencode-path", "p.jsonc", "--dry-run"}); err != nil || !opts.initOpencode || opts.opencodePath != "p.jsonc" || !opts.dryRun {
		t.Fatalf("parseFlags init = %+v err=%v", opts, err)
	}
	if err := runInitOpencode(&out, mustLoadConfig(t, cfgPath), dir, false); err == nil {
		t.Fatal("directory opencode path must fail")
	}
	bad := filepath.Join(dir, "bad.jsonc")
	if err := os.WriteFile(bad, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runInitOpencode(&out, mustLoadConfig(t, cfgPath), bad, false); err == nil {
		t.Fatal("invalid JSONC must fail")
	}
	if err := os.WriteFile(bad, []byte(`{"providers": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runInitOpencode(&out, mustLoadConfig(t, cfgPath), bad, false); err == nil || !strings.Contains(err.Error(), "providers must be") {
		t.Fatal("non-object providers must fail")
	}
	if err := os.WriteFile(bad, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runInitOpencode(&out, mustLoadConfig(t, cfgPath), bad, false); err == nil {
		t.Fatal("non-object root must fail")
	}

	cfg := mustLoadConfig(t, cfgPath)
	// Existing empty providers object and an existing served model stay intact.
	data := []byte("{\n  \"model\": \"librewrap/free\",\n  \"providers\": {}\n}\n")
	merged, model, err := mergeOpencodeConfig(data, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if model != "librewrap/auto" {
		t.Fatalf("preferred model = %q", model)
	}
	if !strings.Contains(string(merged), `"model": "librewrap/free"`) {
		t.Fatalf("served default model was overwritten:\n%s", merged)
	}
	var doc map[string]any
	if err := json.Unmarshal(jsonc.Strip(merged), &doc); err != nil {
		t.Fatalf("merged invalid: %v\n%s", err, merged)
	}
	// Existing librewrap block is replaced; unrelated provider comments survive.
	withBlock := []byte("{\n  // head\n  \"providers\": {\n    \"other\": {\"name\": \"Other\"},\n    \"librewrap\": {\"old\": true}\n  }\n}\n")
	merged, _, err = mergeOpencodeConfig(withBlock, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), "// head") || !strings.Contains(string(merged), `"other"`) || strings.Contains(string(merged), `"old": true`) {
		t.Fatalf("merge replacement wrong:\n%s", merged)
	}
	if _, _, err := mergeOpencodeConfig([]byte(`{"providers": {}}`), &config.Config{}); err == nil {
		t.Fatal("config without aliases must fail")
	}
}
