package proxy

import (
	"math"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestCostOfUsageSplitsCachedPromptTokens(t *testing.T) {
	mdl := &config.Model{
		CostPer1MInput:       10,
		CostPer1MOutput:      20,
		CostPer1MCachedInput: 2,
	}
	got := costOfUsage(mdl, 1000, 100, 800)
	want := (200*10 + 800*2 + 100*20) / 1_000_000.0
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("costOfUsage = %v, want %v", got, want)
	}
	// Without a cached-input price, full input price applies.
	mdl.CostPer1MCachedInput = 0
	got = costOfUsage(mdl, 1000, 100, 800)
	want = (1000*10 + 100*20) / 1_000_000.0
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("fallback costOfUsage = %v, want %v", got, want)
	}
	// Cached count is clamped to input count.
	if got := costOfUsage(&config.Model{CostPer1MInput: 10, CostPer1MCachedInput: 1}, 100, 0, 500); math.Abs(got-0.0001) > 1e-12 {
		t.Fatalf("clamped cached cost = %v, want 0.0001", got)
	}
	if got := costOfUsage(&config.Model{CostPer1MInput: 10, CostPer1MCachedInput: 1}, 100, 0, -5); math.Abs(got-0.001) > 1e-12 {
		t.Fatalf("negative cached cost = %v, want 0.001", got)
	}
}

func TestActualCostUsesCachedUsageWhenNotTrusted(t *testing.T) {
	mdl := &config.Model{CostPer1MInput: 10, CostPer1MOutput: 20, CostPer1MCachedInput: 2}
	cached := 800
	res := attemptResult{usage: &usageInfo{PromptTokens: 1000, CompletionTokens: 100, PromptTokensDetails: &struct {
		CachedTokens int `json:"cached_tokens"`
	}{CachedTokens: cached}}}
	prov := &config.Provider{TrustUsageCost: false}
	got := actualCost(prov, res, mdl, 1000, 100)
	want := (200*10 + 800*2 + 100*20) / 1_000_000.0
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("actualCost = %v, want %v", got, want)
	}
}
