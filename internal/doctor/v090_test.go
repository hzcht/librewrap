package doctor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestLegacyBudgetWarning(t *testing.T) {
	cfg := &config.Config{
		Aliases: map[string]*config.Alias{
			"librewrap/legacy": {
				Type: "direct", Provider: "p", Model: "m", BudgetGuardEnforced: true,
			},
			"librewrap/named": {
				Type: "direct", Provider: "p", Model: "m", BudgetGuardEnforced: true, Budget: "premium",
			},
		},
	}
	warnings := strings.Join(configWarnings(cfg), "\n")
	if !strings.Contains(warnings, "alias librewrap/legacy: legacy budget_guard_enforced") || !strings.Contains(warnings, "migrate-budgets") {
		t.Fatalf("legacy warnings = %q", warnings)
	}
	if strings.Contains(warnings, "alias librewrap/named: legacy") {
		t.Fatalf("named budget alias flagged as legacy: %q", warnings)
	}
}

func TestBillingBlockedFromStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stats" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"config_loaded_at":"2026-12-29T10:00:00Z","provider_cooldowns":{"abliteration":{"reason":"billing_blocked","last_status":402},"other":{"reason":"quota_exhausted","last_status":429}}}`))
	}))
	defer srv.Close()
	check := &ServerCheck{}
	_ = fetchConfigLoadedAt(context.Background(), srv.Client(), srv.URL, nil, check)
	if len(check.BillingBlocked) != 1 || check.BillingBlocked[0] != "abliteration (HTTP 402)" {
		t.Fatalf("billing blocked = %+v", check.BillingBlocked)
	}
}
