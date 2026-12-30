package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

func TestModelsEndpointAndAuth(t *testing.T) {
	t.Setenv("TEST_KEY_1", "key1")
	t.Setenv("TEST_KEY_2", "key2")
	t.Setenv("TEST_KEY_3", "key3")
	t.Setenv("TEST_CLIENT_KEY", "client-secret")
	yaml := strings.Replace(
		testConfigYAML("http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "priority", false, "10"),
		"first_token_timeout_sec: 2",
		"api_key: \"${TEST_CLIENT_KEY}\"\n  first_token_timeout_sec: 2",
		1,
	)
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.BudgetGuard.StoragePath = filepath.Join(t.TempDir(), "usage.json")
	guard, err := budget.New(budget.Options{StoragePath: cfg.BudgetGuard.StoragePath, Currency: "RUB", DailyLimit: 10, MonthlyLimit: 1000})
	if err != nil {
		t.Fatalf("budget.New: %v", err)
	}
	srv := New(cfg, guard, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	get := func(path, auth string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	if resp, _ := get("/v1/models", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no auth status = %d", resp.StatusCode)
	}
	if resp, _ := get("/v1/models", "Bearer wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong auth status = %d", resp.StatusCode)
	}
	resp, body := get("/v1/models", "Bearer client-secret")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("good auth status = %d body=%s", resp.StatusCode, body)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("models json: %v", err)
	}
	ids := map[string]bool{}
	for _, m := range list.Data {
		ids[m.ID] = true
	}
	if !ids["librewrap/free"] || !ids["librewrap/premium"] {
		t.Fatalf("models = %+v", ids)
	}
	if resp, _ := get("/healthz", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz without auth status = %d", resp.StatusCode)
	}
}
