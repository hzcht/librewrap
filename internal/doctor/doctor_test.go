package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func startLocalGateway(t *testing.T, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ts := httptest.NewUnstartedServer(handler)
	ts.Listener = ln
	ts.Start()
	t.Cleanup(ts.Close)
	return ln.Addr().String()
}

func healthyGateway(startedAt, loadedAt string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "service": "librewrap", "version": "test", "started_at": startedAt,
		})
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"config_loaded_at": loadedAt})
	})
	return mux
}

func TestRunHealthyAndWarnings(t *testing.T) {
	const envKey = "DOC_TEST_KEY_UNIQUE"
	t.Setenv(envKey, "")
	if err := os.Unsetenv(envKey); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer doc-secret" {
			t.Errorf("unexpected upstream request %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer direct.Close()
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer notFound.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	now := time.Now().UTC().Add(-10 * time.Second).Format(time.RFC3339)
	listen := startLocalGateway(t, healthyGateway(now, now))
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte(envKey+"=doc-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	yaml := `
# ${DOC_MISSING_KEY_UNIQUE} is intentionally absent from env and env file
version: "1"
server:
  listen: "` + listen + `"
  watch_config: false
budget_guard:
  currency: RUB
  limits:
    daily: 100
    monthly: 1000
  storage_path: "` + filepath.ToSlash(filepath.Join(dir, "usage.json")) + `"
  assumed_max_output_tokens: 1024
providers:
  p1:
    base_url: "` + upstream.URL + `/v1"
    api_key: "${` + envKey + `}"
    models:
      m1:
        upstream_name: "u1"
        cost_per_1m_input: 0
        cost_per_1m_output: 0
        max_output_tokens: 16384
  p2:
    base_url: "` + direct.URL + `/v1"
    api_key: "${` + envKey + `}"
    proxy_url: "direct"
    models:
      m: {upstream_name: "u"}
  p3:
    base_url: "` + notFound.URL + `/v1"
    api_key: "${` + envKey + `}"
    models:
      m: {upstream_name: "u"}
  p4:
    base_url: "` + broken.URL + `/v1"
    api_key: "${` + envKey + `}"
    models:
      m: {upstream_name: "u"}
  p5:
    base_url: "` + closedURL + `/v1"
    api_key: "${` + envKey + `}"
    models:
      m: {upstream_name: "u"}
aliases:
  librewrap/free:
    type: pool
    sticky:
      enabled: false
    fallback_policy:
      max_retries: 0
    pool:
      - provider: p1
        model: m1
      - provider: p3
        model: m
  a/enforced:
    type: direct
    provider: p1
    model: m1
    budget_guard_enforced: true
`
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := Run(context.Background(), Options{ConfigPath: cfgPath, EnvPath: envPath})
	if !rep.ConfigOK || rep.ConfigError != "" {
		t.Fatalf("config check failed: %+v", rep)
	}
	if len(rep.Providers) != 5 {
		t.Fatalf("providers = %+v", rep.Providers)
	}
	byName := map[string]ProviderCheck{}
	for _, p := range rep.Providers {
		byName[p.Provider] = p
	}
	if p := byName["p1"]; !p.OK || p.HTTPStatus != 200 || p.Route != "env" {
		t.Fatalf("p1 = %+v", p)
	}
	if p := byName["p2"]; p.OK || p.Note != "authentication failed" || p.Route != "direct" {
		t.Fatalf("p2 = %+v", p)
	}
	if p := byName["p3"]; p.OK || p.Note != "models endpoint unsupported" {
		t.Fatalf("p3 = %+v", p)
	}
	if p := byName["p4"]; p.OK || p.Route != "env" || !strings.Contains(p.Note, "HTTP 500") {
		t.Fatalf("p4 = %+v", p)
	}
	if p := byName["p5"]; p.OK || p.Note == "" {
		t.Fatalf("p5 = %+v", p)
	}
	if !rep.Server.Reachable || rep.Server.Service != "librewrap" || rep.Server.ConfigLoadedAt != now {
		t.Fatalf("server = %+v", rep.Server)
	}
	if rep.Budget == nil || rep.Budget.Currency != "RUB" {
		t.Fatalf("budget = %+v", rep.Budget)
	}
	if rep.OK {
		t.Fatal("report with failing providers must not be OK")
	}
	var envSeen bool
	for _, ref := range rep.EnvRefs {
		if ref.Name == envKey {
			envSeen = true
			if !ref.InEnvFile || ref.InEnv {
				t.Fatalf("env ref = %+v", ref)
			}
		}
	}
	if !envSeen {
		t.Fatalf("env refs missing key: %+v", rep.EnvRefs)
	}
	joined := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{"DOC_MISSING_KEY_UNIQUE", "max_retries=0", "assumed_max_output_tokens=1024", "config_changed_after_start"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings missing %q:\n%s", want, joined)
		}
	}
}

func TestRunAllHealthyAndJSONText(t *testing.T) {
	const envKey = "DOC_TEST_OK_KEY"
	t.Setenv(envKey, "k")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()
	now := time.Now().UTC()
	listen := startLocalGateway(t, healthyGateway(now.Format(time.RFC3339), now.Format(time.RFC3339)))
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("BAD LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	yaml := `
version: "1"
server:
  listen: "` + listen + `"
  api_key: "${` + envKey + `}"
budget_guard:
  currency: RUB
  limits: {daily: 0, monthly: 0}
  storage_path: "` + filepath.ToSlash(filepath.Join(dir, "usage.json")) + `"
providers:
  p:
    base_url: "` + upstream.URL + `"
    api_key: "${` + envKey + `}"
    models:
      m: {upstream_name: "u"}
aliases:
  librewrap/free:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := Run(context.Background(), Options{ConfigPath: cfgPath, EnvPath: envPath})
	if !rep.OK || !rep.ConfigOK || !rep.Server.Reachable {
		t.Fatalf("expected healthy report: %+v", rep)
	}
	if rep.Server.ConfigLoadedAt != "" {
		t.Fatalf("authenticated server must skip /stats: %+v", rep.Server)
	}
	if len(rep.Warnings) == 0 || !strings.Contains(strings.Join(rep.Warnings, "\n"), "env file unreadable") {
		t.Fatalf("expected env file unreadable warning: %+v", rep.Warnings)
	}
	var jsonBuf, textBuf strings.Builder
	if err := WriteJSON(&jsonBuf, rep); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if !strings.Contains(jsonBuf.String(), `"config_ok": true`) {
		t.Fatalf("json output = %s", jsonBuf.String())
	}
	if err := WriteText(&textBuf, rep); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	for _, want := range []string{"config: OK", "env " + envKey, "PROVIDER", "server: reachable", "budget:", "warning:", "summary: ok"} {
		if !strings.Contains(textBuf.String(), want) {
			t.Fatalf("text output missing %q:\n%s", want, textBuf.String())
		}
	}
	if err := WriteJSON(failingWriter{}, rep); err == nil {
		t.Fatal("WriteJSON must propagate errors")
	}
	if err := WriteText(failingWriter{}, rep); err == nil {
		t.Fatal("WriteText must propagate errors")
	}
}

func TestRunConfigErrorAndServerVariants(t *testing.T) {
	rep := Run(context.Background(), Options{ConfigPath: filepath.Join(t.TempDir(), "missing.yaml")})
	if rep.ConfigOK || rep.ConfigError == "" || rep.OK || len(rep.Warnings) == 0 {
		t.Fatalf("missing config report = %+v", rep)
	}
	var buf strings.Builder
	if err := WriteText(&buf, rep); err != nil || !strings.Contains(buf.String(), "config: FAILED") || !strings.Contains(buf.String(), "config_error:") {
		t.Fatalf("text=%s err=%v", buf.String(), err)
	}

	const key = "DOC_SERVER_VARIANT_KEY"
	t.Setenv(key, "k")
	cases := []struct {
		name    string
		handler http.HandlerFunc
		note    string
	}{
		{"http-500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, "HTTP 500"},
		{"bad-json", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("nope")) }, "not JSON"},
		{"wrong-service", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) }, "service=librewrap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listen := startLocalGateway(t, http.HandlerFunc(tc.handler))
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			yaml := `
version: "1"
server:
  listen: "` + listen + `"
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${` + key + `}"
    models:
      m: {upstream_name: "u"}
aliases:
  a:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
			if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			rep := Run(context.Background(), Options{ConfigPath: cfgPath})
			if rep.Server.Reachable || !strings.Contains(rep.Server.Note, tc.note) {
				t.Fatalf("server = %+v", rep.Server)
			}
		})
	}
}

func TestRouteLabelAndLocalDialAddr(t *testing.T) {
	cfg := &config.Config{Proxy: config.ProxyConfig{URL: "direct"}}
	prov := &config.Provider{}
	if got := RouteLabel(cfg, prov); got != "direct" {
		t.Fatalf("direct label = %q", got)
	}
	cfg.Proxy.URL = "http://127.0.0.1:7890"
	if got := RouteLabel(cfg, prov); got != "proxy" {
		t.Fatalf("proxy label = %q", got)
	}
	prov.ProxyURL = "direct"
	if got := RouteLabel(cfg, prov); got != "direct" {
		t.Fatalf("provider direct label = %q", got)
	}
	cfg.Proxy.URL = ""
	prov.ProxyURL = ""
	if got := RouteLabel(cfg, prov); got != "env" {
		t.Fatalf("env label = %q", got)
	}
	for in, want := range map[string]string{
		"0.0.0.0:8080": "127.0.0.1:8080",
		"[::]:8080":    "127.0.0.1:8080",
		"127.0.0.1:1":  "127.0.0.1:1",
		"nohost":       "nohost",
	} {
		if got := localDialAddr(in); got != want {
			t.Fatalf("localDialAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDoctorBudgetMismatch(t *testing.T) {
	const key = "DOC_BUDGET_KEY"
	t.Setenv(key, "k")
	dir := t.TempDir()
	ledger := filepath.Join(dir, "usage.json")
	if err := os.WriteFile(ledger, []byte(`{"currency":"USD","spent_daily":{},"spent_monthly":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	listen := startLocalGateway(t, healthyGateway(time.Now().UTC().Format(time.RFC3339), ""))
	cfgPath := filepath.Join(dir, "config.yaml")
	yaml := `
version: "1"
server:
  listen: "` + listen + `"
budget_guard:
  currency: RUB
  limits: {daily: 1, monthly: 2}
  storage_path: "` + filepath.ToSlash(ledger) + `"
providers:
  p:
    base_url: "http://127.0.0.1:1"
    api_key: "${` + key + `}"
    models:
      m: {upstream_name: "u"}
aliases:
  a:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := Run(context.Background(), Options{ConfigPath: cfgPath})
	if rep.Budget != nil || !strings.Contains(strings.Join(rep.Warnings, "\n"), "budget ledger check failed") {
		t.Fatalf("expected budget warning: %+v", rep)
	}
}
