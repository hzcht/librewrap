package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBillingClassification(t *testing.T) {
	body := []byte(`{"error":{"code":"insufficient_credits","message":"Billing account is not in good standing for this request."}}`)
	if !isBillingError(body) || !isQuotaError(body) {
		t.Fatal("insufficient_credits must be both quota and billing classified")
	}
	if isBillingError([]byte(`{"error":{"message":"free_tier_limit_reached"}}`)) {
		t.Fatal("free tier limit must not be billing")
	}
	if got := failureClassForStatus(http.StatusPaymentRequired, true, body); got != billingBlockedReason {
		t.Fatalf("failure class = %q", got)
	}
}

func TestBillingBlockedCoolsProviderAndSurfacesReason(t *testing.T) {
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_credits","message":"Billing account is not in good standing for this request.","type":"billing_error"}}`))
	}))
	defer p1.Close()
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer p2.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 100, monthly: 1000}
providers:
  p1:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m1: {upstream_name: "m1"}
  p2:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m2: {upstream_name: "m2"}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool:
      - {provider: p1, model: m1, priority: 1}
      - {provider: p2, model: m2, priority: 2}
`, p1.URL, p2.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, body := doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Librewrap-Provider") != "p2" {
		t.Fatalf("chat status=%d provider=%q body=%s", resp.StatusCode, resp.Header.Get("X-Librewrap-Provider"), body)
	}
	stats := getStats(t, ts.URL)
	cd, ok := stats.ProviderCooldowns["p1"]
	if !ok || cd.Reason != billingBlockedReason || cd.LastStatus != http.StatusPaymentRequired || cd.CoolingUntil == "" {
		t.Fatalf("provider cooldown = %+v ok=%v", cd, ok)
	}
	found := false
	for _, item := range stats.Cooldowns {
		if item.Provider == "p1" && item.Model == "m1" && item.Reason == billingBlockedReason && item.Cooling {
			found = true
		}
	}
	if !found {
		t.Fatalf("candidate billing cooldown missing: %+v", stats.Cooldowns)
	}
	res, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(raw), `librewrap_provider_cooldown_active{provider="p1",reason="billing_blocked"} 1`) {
		t.Fatalf("metrics missing billing cooldown:\n%s", raw)
	}
}
