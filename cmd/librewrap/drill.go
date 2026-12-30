package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/proxy"
)

// runDrill exercises the paid reserve -> commit path and the keyless local
// tier against in-process loopback upstreams. It never touches the production
// ledger, config or configured providers.
func runDrill(w io.Writer, tier string) error {
	switch tier {
	case "", "all":
		tier = "all"
	case "cheap", "local":
	default:
		return fmt.Errorf("drill tier must be \"cheap\", \"local\" or \"all\" (got %q)", tier)
	}

	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer drill-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"missing drill key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"paid drill ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer paid.Close()

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"local runtime must not send a key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"local drill ok"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	defer local.Close()

	tmpDir, err := os.MkdirTemp("", "librewrap-drill-*")
	if err != nil {
		return fmt.Errorf("drill temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	storage := filepath.Join(tmpDir, "usage.json")
	yaml := fmt.Sprintf(`
version: "1"
server:
  listen: "127.0.0.1:18080"
  first_token_timeout_sec: 5
  failover_deadline_sec: 5
budget_guard:
  currency: RUB
  limits: {daily: 10, monthly: 10}
  budgets:
    cheap: {daily_limit: 5, monthly_limit: 10}
  storage_path: %q
providers:
  drill-paid:
    base_url: %q
    api_key: "${DRILL_KEY}"
    models:
      m:
        upstream_name: "m"
        cost_per_1m_input: 1000
        cost_per_1m_output: 1000
  drill-local:
    base_url: %q
    runtime: ollama
    models:
      m: {upstream_name: "m"}
aliases:
  drill/cheap:
    type: pool
    strategy: priority
    budget: cheap
    sticky: {enabled: false}
    fallback_policy: {enabled: false}
    pool: [{provider: drill-paid, model: m, priority: 1}]
  drill/local:
    type: direct
    provider: drill-local
    model: m
    fallback_policy: {enabled: false}
`, storage, paid.URL+"/v1", local.URL+"/v1")
	cfg, err := config.ParseWithLookup([]byte(yaml), func(name string) (string, bool) {
		if name == "DRILL_KEY" {
			return "drill-key", true
		}
		return "", false
	})
	if err != nil {
		return fmt.Errorf("drill config: %w", err)
	}
	guard, err := budget.New(budget.Options{
		DayBoundary:  cfg.BudgetGuard.DayBoundary,
		Budgets:      cfg.BudgetGuard.BudgetConfigs(),
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		return fmt.Errorf("drill budget: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := proxy.New(cfg, guard, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	runTier := func(tierName, model, wantProvider string, wantSpend bool) error {
		before := guard.Status()
		beforeNamed := guard.NamedStatuses()["cheap"]
		body := fmt.Sprintf(`{"model":%q,"max_tokens":5,"messages":[{"role":"user","content":"drill"}]}`, model)
		resp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewBufferString(body))
		if err != nil {
			return fmt.Errorf("drill %s request: %w", tierName, err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("drill %s status=%d body=%s", tierName, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		if got := resp.Header.Get("X-Librewrap-Provider"); got != wantProvider {
			return fmt.Errorf("drill %s provider=%q, want %q", tierName, got, wantProvider)
		}
		after := guard.Status()
		afterNamed := guard.NamedStatuses()["cheap"]
		if after.Reserved != 0 || afterNamed.Reserved != 0 {
			return fmt.Errorf("drill %s left reserved=%v/%v, want 0", tierName, after.Reserved, afterNamed.Reserved)
		}
		spent := (after.SpentToday - before.SpentToday) + (afterNamed.SpentToday - beforeNamed.SpentToday)
		if wantSpend && spent <= 0 {
			return fmt.Errorf("drill %s spent=%v, want positive reserve/commit spend", tierName, spent)
		}
		if !wantSpend && spent != 0 {
			return fmt.Errorf("drill %s spent=%v, want 0", tierName, spent)
		}
		_, _ = fmt.Fprintf(w, "drill %s: OK provider=%s status=200 spent=%.6f RUB reserved=0\n", tierName, wantProvider, spent)
		return nil
	}

	if tier == "all" || tier == "cheap" {
		if err := runTier("cheap", "drill/cheap", "drill-paid", true); err != nil {
			return err
		}
	}
	if tier == "all" || tier == "local" {
		if err := runTier("local", "drill/local", "drill-local", false); err != nil {
			return err
		}
	}
	return nil
}
