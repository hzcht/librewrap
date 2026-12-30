package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestStripJSONC(t *testing.T) {
	raw := []byte("{\n // line comment\n \"url\": \"http://x//y\", /* block\n comment */ \"n\": 1,\n \"arr\": [1, 2,],\n}\n")
	got := string(stripJSONC(raw))
	for _, want := range []string{`"url": "http://x//y"`, `"n": 1`, `"arr": [1, 2]`} {
		if !strings.Contains(got, want) {
			t.Fatalf("stripJSONC missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "comment") {
		t.Fatalf("stripJSONC kept comments:\n%s", got)
	}
}

func opencodeTestConfig(t *testing.T, ctxWindow, maxOut int) *config.Config {
	t.Helper()
	t.Setenv("DOC_OC_KEY", "k")
	yaml := `
version: "1"
server:
  listen: "127.0.0.1:18080"
budget_guard:
  currency: RUB
  limits: {daily: 1, monthly: 2}
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${DOC_OC_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  librewrap/free:
    type: pool
    context_window: 256000
    max_output_tokens: 65536
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.Providers["p"].Models["m"].ContextWindow = ctxWindow
	cfg.Providers["p"].Models["m"].MaxOutputTokens = maxOut
	return cfg
}

func TestCheckOpencodeWarnings(t *testing.T) {
	cfg := opencodeTestConfig(t, 32000, 8192)
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode.jsonc")
	content := `{
  // opencode user config
  "providers": {
    "librewrap": {
      "settings": { "baseURL": "http://127.0.0.1:18080/v1", },
      "models": {
        "free": { "modelID": "librewrap/free", "limit": { "context": 128000, "output": 16384, }, },
        "ghost": { "modelID": "librewrap/ghost", },
      },
    },
  },
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(checkOpencode(cfg, path), "\n")
	for _, want := range []string{
		"opencode_context_mismatch: librewrap/free limit.context=128000, librewrap reports 256000",
		"opencode_output_mismatch: librewrap/free limit.output=16384, librewrap reports 65536",
		"opencode_unknown_model: providers.librewrap.models.ghost",
	} {
		if !strings.Contains(warnings, want) {
			t.Fatalf("warnings missing %q:\n%s", want, warnings)
		}
	}

	matching := filepath.Join(dir, "matching.json")
	if err := os.WriteFile(matching, []byte(`{"providers":{"librewrap":{"settings":{"baseURL":"http://127.0.0.1:18080/v1"},"models":{"free":{"modelID":"librewrap/free","limit":{"context":256000,"output":65536}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := checkOpencode(cfg, matching); len(got) != 0 {
		t.Fatalf("matching opencode produced warnings: %v", got)
	}

	badURL := filepath.Join(dir, "badurl.json")
	if err := os.WriteFile(badURL, []byte(`{"providers":{"librewrap":{"settings":{"baseURL":"http://127.0.0.1:9999/v1"},"models":{}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(checkOpencode(cfg, badURL), "\n"); !strings.Contains(got, "opencode_base_url_mismatch") {
		t.Fatalf("bad url warnings = %v", got)
	}
	if got := strings.Join(checkOpencode(cfg, filepath.Join(dir, "missing.json")), "\n"); !strings.Contains(got, "opencode config unreadable") {
		t.Fatalf("missing warnings = %v", got)
	}
	if got := strings.Join(checkOpencode(cfg, filepath.Join(dir, "bad.json")), "\n"); !strings.Contains(got, "unreadable") {
		t.Fatalf("missing bad warnings = %v", got)
	}
	invalid := filepath.Join(dir, "invalid.jsonc")
	if err := os.WriteFile(invalid, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(checkOpencode(cfg, invalid), "\n"); !strings.Contains(got, "invalid JSON") {
		t.Fatalf("invalid warnings = %v", got)
	}
	noProvider := filepath.Join(dir, "noprovider.json")
	if err := os.WriteFile(noProvider, []byte(`{"providers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(checkOpencode(cfg, noProvider), "\n"); !strings.Contains(got, "opencode_missing_provider") {
		t.Fatalf("no provider warnings = %v", got)
	}
}

func TestDoctorOpencodeIntegrationAndMetadataWarnings(t *testing.T) {
	const key = "DOC_P0_KEY"
	t.Setenv(key, "k")
	listen := startLocalGateway(t, healthyGateway(time.Now().UTC().Format(time.RFC3339), ""))
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yaml := `
version: "1"
server:
  listen: "` + listen + `"
budget_guard:
  currency: RUB
  limits: {daily: 1, monthly: 2}
  storage_path: "` + filepath.ToSlash(filepath.Join(dir, "usage.json")) + `"
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${` + key + `}"
    models:
      m: {upstream_name: "u"}
aliases:
  librewrap/free:
    type: pool
    context_window: 256000
    max_output_tokens: 65536
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ocPath := filepath.Join(dir, "opencode.jsonc")
	oc := `{"providers":{"librewrap":{"settings":{"baseURL":"http://` + listen + `/v1"},"models":{"free":{"modelID":"librewrap/free","limit":{"context":128000}}}}}}`
	if err := os.WriteFile(ocPath, []byte(oc), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := Run(context.Background(), Options{ConfigPath: cfgPath, OpencodePath: ocPath})
	joined := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{"opencode_context_mismatch", "models without context_window", "models without max_output_tokens"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings missing %q:\n%s", want, joined)
		}
	}
	if resolveOpencodePath(ocPath) != ocPath {
		t.Fatalf("explicit opencode path not preserved")
	}
}

func TestStalenessBinaryOverrideAndGoRunDetection(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "librewrap.exe")
	if err := os.WriteFile(exe, []byte("bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(exe, future, future); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	rep := Report{Server: ServerCheck{Reachable: true, StartedAt: started}}
	checkStaleness(&rep, filepath.Join(dir, "missing.yaml"), exe)
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "server_stale_binary") {
		t.Fatalf("expected stale warning: %v", rep.Warnings)
	}
	rep2 := Report{Server: ServerCheck{Reachable: true, StartedAt: time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)}}
	checkStaleness(&rep2, filepath.Join(dir, "missing.yaml"), exe)
	if strings.Contains(strings.Join(rep2.Warnings, "\n"), "server_stale_binary") {
		t.Fatalf("unexpected stale warning for old binary: %v", rep2.Warnings)
	}
	if !isGoRunTempBinary(`C:\Users\i\AppData\Local\Temp\go-build123\b001\exe\librewrap.exe`) {
		t.Fatal("go-build temp binary must be detected")
	}
	if !isGoRunTempBinary(filepath.Join(os.TempDir(), "librewrap-test.exe")) {
		t.Fatal("temp dir binary must be detected")
	}
	if isGoRunTempBinary(filepath.Join(string(filepath.Separator), "opt", "librewrap", "librewrap.exe")) {
		t.Fatal("normal binary path must not be treated as go run temp")
	}
	bad := Report{Server: ServerCheck{Reachable: true, StartedAt: "not-time"}}
	checkStaleness(&bad, filepath.Join(dir, "missing.yaml"), "")
	if !strings.Contains(strings.Join(bad.Warnings, "\n"), "not RFC3339") {
		t.Fatalf("bad started_at warning missing: %v", bad.Warnings)
	}
}
