package proxy

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestClassifyFailure(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name         string
		status       int
		body         string
		retryAfter   string
		retryList    []int
		wantRetry    bool
		wantSkip     bool
		wantQuota    bool
		wantResetMin time.Duration
	}{
		{"401", 401, "", "", nil, true, true, false, 0},
		{"403", 403, "", "", nil, true, true, false, 0},
		{"429 plain", 429, `{"error":{"message":"slow down"}}`, "", nil, true, false, false, 0},
		{"429 quota date", 429, `{"error":{"message":"free_tier_limit_reached; next 3 Jan 2027 at 15:13 UTC"}}`, "", nil, true, true, true, time.Hour},
		{"402 quota retry-after", 402, `{"error":{"message":"insufficient_quota"}}`, "60", nil, true, true, true, 60 * time.Second},
		{"402 insufficient balance", 402, `{"error":{"message":"Insufficient Balance"}}`, "", nil, true, true, true, 0},
		{"429 free quota exhausted", 429, `{"error":{"message":"free_quota_exhausted"}}`, "", nil, true, true, true, 0},
		{"402 non-quota", 402, `{"error":{"message":"pay up"}}`, "", nil, false, false, false, 0},
		{"400 generic", 400, `{"error":{"message":"bad request"}}`, "", nil, false, false, false, 0},
		{"400 capability", 400, `{"error":{"code":"context_length_exceeded"}}`, "", nil, true, false, false, 0},
		{"404 capability", 404, `{"error":{"message":"model_not_found"}}`, "", nil, true, false, false, 0},
		{"404 generic", 404, `{"error":{"message":"nope"}}`, "", nil, false, false, false, 0},
		{"404 configured", 404, `{"error":{"message":"nope"}}`, "", []int{404}, true, false, false, 0},
		{"408", 408, "", "", nil, true, false, false, 0},
		{"413 capability", 413, `{"error":{"message":"input too long"}}`, "", nil, true, false, false, 0},
		{"413 groq tpm", 413, `{"error":{"message":"Request too large for model ` + "`openai/gpt-oss-120b`" + ` on tokens per minute (TPM): Limit 8000, Requested 32810, please reduce your message size and try again."}}`, "187", nil, true, false, false, 0},
		{"422 capability", 422, `{"error":{"message":"unsupported_parameter tools"}}`, "", nil, true, false, false, 0},
		{"500", 500, "boom", "", nil, true, false, false, 0},
		{"418", 418, "teapot", "", nil, false, false, false, 0},
	}
	for _, tc := range cases {
		retry, skip, quota, delay := classifyFailure(tc.status, []byte(tc.body), tc.retryAfter, tc.retryList, now)
		if retry != tc.wantRetry || skip != tc.wantSkip || quota != tc.wantQuota {
			t.Fatalf("%s: got retry=%v skip=%v quota=%v", tc.name, retry, skip, quota)
		}
		if tc.wantResetMin > 0 {
			if delay < tc.wantResetMin-time.Second {
				t.Fatalf("%s: reset delay %v too small", tc.name, delay)
			}
		} else if delay != 0 {
			t.Fatalf("%s: unexpected reset delay %v", tc.name, delay)
		}
	}
}

func TestExtractQuotaReset(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		body       string
		retryAfter string
		want       time.Duration
		tolerance  time.Duration
	}{
		{"retry-after header", `{}`, "5", 5 * time.Second, 0},
		{"metadata ms epoch", `{"error":{"metadata":{"headers":{"X-RateLimit-Reset":` + strconv.FormatInt(now.Add(2*time.Hour).UnixMilli(), 10) + `}}}}`, "", 2 * time.Hour, 2 * time.Second},
		{"metadata string lowercase", `{"error":{"metadata":{"headers":{"x-ratelimit-reset":"` + strconv.FormatInt(now.Add(time.Hour).Unix(), 10) + `"}}}}`, "", time.Hour, 2 * time.Second},
		{"metadata retry-after", `{"error":{"metadata":{"headers":{"Retry-After":"30"}}}}`, "", 30 * time.Second, 0},
		{"reset_at rfc3339", `{"reset_at":"` + now.Add(3*time.Hour).Format(time.RFC3339) + `"}`, "", 3 * time.Hour, 0},
		{"resets_at unix", `{"resets_at":"` + strconv.FormatInt(now.Add(4*time.Hour).Unix(), 10) + `"}`, "", 4 * time.Hour, 2 * time.Second},
		{"date in message", `{"error":{"message":"next 2 Jan 2027 at 15:04 UTC"}}`, "", 123*time.Hour + 4*time.Minute, 0},
		{"rfc3339 in message", `{"error":{"message":"wait until ` + now.Add(5*time.Hour).Format(time.RFC3339) + `"}}`, "", 5 * time.Hour, 0},
		{"reset in seconds", `{"error":{"message":"retry available in 45 seconds"}}`, "", 45 * time.Second, 0},
		{"raw non-json text", `quota exceeded; reset in 15 sec`, "", 15 * time.Second, 0},
		{"none", `{"error":{"message":"nope"}}`, "", 0, 0},
	}
	for _, tc := range cases {
		got := extractQuotaReset([]byte(tc.body), tc.retryAfter, now)
		if tc.want == 0 {
			if got != 0 {
				t.Fatalf("%s: got %v, want 0", tc.name, got)
			}
			continue
		}
		diff := got - tc.want
		if diff < 0 {
			diff = -diff
		}
		if diff > tc.tolerance {
			t.Fatalf("%s: got %v, want %v (+/- %v)", tc.name, got, tc.want, tc.tolerance)
		}
	}
}

func TestParseResetValueEdges(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if parseResetValue("", now) != 0 || parseResetValue("garbage", now) != 0 {
		t.Fatal("empty/garbage must be zero")
	}
	if parseResetValue(strconv.FormatInt(now.Add(-time.Hour).Unix(), 10), now) != 0 {
		t.Fatal("past unix seconds must be zero")
	}
	if parseResetValue(now.Add(-time.Hour).Format(time.RFC3339), now) != 0 {
		t.Fatal("past RFC3339 must be zero")
	}
	if got := parseResetValue(now.Add(90*time.Second).Format(http.TimeFormat), now); got != 90*time.Second {
		t.Fatalf("http date reset = %v", got)
	}
	if toString(nil) != "" || toString(true) != "" {
		t.Fatal("toString default must be empty")
	}
	if tokens := []string{"insufficient_quota", "Rate limit exceeded", "quota exceeded", "Insufficient Balance", "free_quota_exhausted", "billing_no_api_budget_configured"}; func() bool {
		for _, tok := range tokens {
			if !isQuotaError([]byte(tok)) {
				return false
			}
		}
		return true
	}() == false {
		t.Fatal("isQuotaError token mismatch")
	}
	if isQuotaError([]byte("bad request")) || isModelCapabilityError([]byte("bad request")) {
		t.Fatal("generic errors must not match capability or quota tokens")
	}
}

func TestFilterByCapabilitiesAndAliasLimits(t *testing.T) {
	falseVal := false
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": {Models: map[string]*config.Model{
			"notools": {SupportsTools: &falseVal, ContextWindow: 100, MaxOutputTokens: 10},
			"big":     {ContextWindow: 100000, MaxOutputTokens: 4096},
			"narrow":  {ContextWindow: 50},
		}},
	}}
	alias := &config.Alias{Type: "pool", Pool: []config.PoolEntry{
		{Provider: "p", Model: "notools"},
		{Provider: "p", Model: "big"},
	}}
	cands := []candidate{{provider: "p", model: "notools"}, {provider: "p", model: "big"}}
	req := map[string]any{"tools": []any{map[string]any{"type": "function"}}}
	out, code := filterByCapabilities(cfg, alias, cands, req, []byte(`{"tools":[1]}`))
	if code != "" || len(out) != 1 || out[0].model != "big" {
		t.Fatalf("tools filter = %+v code=%q", out, code)
	}
	onlyNoTools := []candidate{{provider: "p", model: "notools"}}
	if out, code := filterByCapabilities(cfg, alias, onlyNoTools, req, []byte(`{}`)); code != "no_tools_capable_model" || out != nil {
		t.Fatalf("all notools = %+v %q", out, code)
	}
	large := []byte(strings.Repeat("x", 400))
	narrow := []candidate{{provider: "p", model: "narrow"}}
	if out, code := filterByCapabilities(cfg, alias, narrow, map[string]any{}, large); code != "context_length_exceeded" || out != nil {
		t.Fatalf("narrow context = %+v %q", out, code)
	}
	if out, code := filterByCapabilities(cfg, alias, []candidate{{provider: "missing", model: "x"}}, map[string]any{}, large); len(out) != 0 || code != "" {
		t.Fatalf("unknown candidate = %+v %q", out, code)
	}
	if hasTools(map[string]any{"tools": []any{}}) || hasTools(map[string]any{}) {
		t.Fatal("empty tools must not count as hasTools")
	}
	if got := estimateContextTokens([]byte("12345")); got != 5/3+32 {
		t.Fatalf("estimateContextTokens = %d", got)
	}

	if ctxLen, maxOut := aliasLimits(cfg, &config.Alias{Type: "pool", ContextWindow: 7, MaxOutputTokens: 3}); ctxLen != 7 || maxOut != 3 {
		t.Fatalf("alias override = %d/%d", ctxLen, maxOut)
	}
	if ctxLen, maxOut := aliasLimits(cfg, &config.Alias{Type: "direct", Provider: "p", Model: "big"}); ctxLen != 100000 || maxOut != 4096 {
		t.Fatalf("direct limits = %d/%d", ctxLen, maxOut)
	}
	if ctxLen, maxOut := aliasLimits(cfg, &config.Alias{Type: "direct", Provider: "p", Model: "missing"}); ctxLen != 0 || maxOut != 0 {
		t.Fatalf("missing direct limits = %d/%d", ctxLen, maxOut)
	}
	if ctxLen, maxOut := aliasLimits(cfg, &config.Alias{Type: "pool", Pool: []config.PoolEntry{
		{Provider: "missing", Model: "x"},
		{Provider: "p", Model: "missing"},
		{Provider: "p", Model: "notools"},
		{Provider: "p", Model: "big"},
	}}); ctxLen != 100 || maxOut != 10 {
		t.Fatalf("pool min limits = %d/%d", ctxLen, maxOut)
	}
	if routeLabel("") != "env" || routeLabel("direct") != "direct" || routeLabel("http://proxy") != "proxy" {
		t.Fatal("routeLabel mismatch")
	}
}

func TestMessageHashesAndLineage(t *testing.T) {
	if hashes, last := messageHashes(map[string]any{}); hashes != nil || last != "" {
		t.Fatal("missing messages must return nil/empty")
	}
	msgs := []any{
		"not-a-map",
		map[string]any{"role": ""},
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "hello"},
		map[string]any{"role": "assistant", "content": "hi"},
	}
	for i := 0; i < 150; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": "u" + strconv.Itoa(i)})
	}
	hashes, last := messageHashes(map[string]any{"messages": msgs})
	if len(hashes) != maxLineageHashes || last == "" {
		t.Fatalf("hashes len=%d last=%q", len(hashes), last)
	}
	convA, lastA := messageHashes(map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "sys1"},
		map[string]any{"role": "user", "content": "u1"},
		map[string]any{"role": "assistant", "content": "a1"},
		map[string]any{"role": "user", "content": "u2"},
	}})
	convB, lastB := messageHashes(map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "summary"},
		map[string]any{"role": "user", "content": "u2"},
	}})
	if !lineageMatch(convB, lastB, convA, lastA) {
		t.Fatal("compacted conversation with matching last user must match lineage")
	}
	short, shortLast := messageHashes(map[string]any{"messages": []any{map[string]any{"role": "user", "content": "u2"}}})
	if lineageMatch(convA, lastA, short, shortLast) {
		t.Fatal("existing entry with fewer than three hashes must never match lineage")
	}
	if lineageMatch(convA, lastA, map[string]struct{}{}, "") {
		t.Fatal("empty existing hashes must not match")
	}
	// Four shared hashes without matching last user must match.
	convC, lastC := messageHashes(map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "sys1"},
		map[string]any{"role": "user", "content": "u1"},
		map[string]any{"role": "assistant", "content": "a1"},
		map[string]any{"role": "system", "content": "extra"},
	}})
	if !lineageMatch(convC, lastC, convA, lastA) {
		t.Fatal("four shared hashes must match lineage")
	}
	if !hasHash(convA, lastA) {
		t.Fatal("hasHash must find existing hash")
	}
}

func TestToolJSONHelpers(t *testing.T) {
	if badToolCallsInJSON([]byte("not json")) != 0 || badToolCallsInJSON([]byte(`{"choices":[]}`)) != 0 {
		t.Fatal("invalid or empty payloads must count 0")
	}
	valid := `{"choices":[{"message":{"tool_calls":[{"function":{"arguments":"{\"path\":\"a\"}"}},{"function":{"arguments":"{}"}}]}}]}`
	if got := badToolCallsInJSON([]byte(valid)); got != 0 {
		t.Fatalf("valid tool calls = %d", got)
	}
	mixed := `{"choices":[{"message":{"tool_calls":[{"function":{"arguments":"{oops"}},{"function":{"arguments":""}}]}}]}`
	if got := badToolCallsInJSON([]byte(mixed)); got != 2 {
		t.Fatalf("invalid tool calls = %d, want 2", got)
	}

	acc := &toolAccumulator{}
	acc.observe([]byte(": keepalive\n"))
	acc.observe([]byte("event: message\n"))
	acc.observe([]byte("data: \n"))
	acc.observe([]byte("data: [DONE]\n"))
	acc.observe([]byte("data: not-json\n"))
	acc.observe([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"a\":"}}]}}]}`))
	acc.observe([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"1}"}}]}}]}`))
	acc.observe([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`))
	if got := acc.invalidCount(); got != 0 {
		t.Fatalf("valid accumulated tools = %d", got)
	}
	bad := &toolAccumulator{}
	bad.observe([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{broken"}}]}}]}`))
	if got := bad.invalidCount(); got != 1 {
		t.Fatalf("bad accumulated tools = %d", got)
	}
	big := &toolAccumulator{}
	bigPart := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"` + strings.Repeat("x", 600<<10) + `"}}]}}]}`
	big.observe([]byte(bigPart))
	big.observe([]byte(bigPart))
	if !big.truncated || big.invalidCount() != 0 {
		t.Fatalf("big accumulator truncated=%v invalid=%d", big.truncated, big.invalidCount())
	}
	big.observe([]byte(bigPart))
}

func TestHealthQuotaAndLimits(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealth(time.Second, 5*time.Second)
	h.now = func() time.Time { return now }
	h.SetPolicy(healthOptions{Base: 0, Max: time.Second})
	if h.base != defaultHealthBaseCooldown || h.max != defaultHealthBaseCooldown || h.quotaMax != defaultHealthBaseCooldown {
		t.Fatalf("defaults after SetPolicy(0,1s,0): base=%v max=%v quota=%v", h.base, h.max, h.quotaMax)
	}
	h.SetPolicy(healthOptions{Base: 2 * time.Second, Max: time.Second})
	if h.base != 2*time.Second || h.max != 2*time.Second || h.quotaMax != 2*time.Second {
		t.Fatalf("clamp after SetPolicy(2s,1s,0): %v %v %v", h.base, h.max, h.quotaMax)
	}
	h.SetPolicy(healthOptions{Base: time.Minute, Max: 2 * time.Minute, QuotaMax: time.Hour})
	c := candidate{provider: "p", model: "m"}
	h.failQuota(c, http.StatusTooManyRequests, 0)
	snap := h.snapshot()
	if len(snap) != 1 || snap[0].Reason != quotaExhaustedReason || snap[0].LastStatus != http.StatusTooManyRequests || !snap[0].Cooling || snap[0].RetryAfterSec < 100 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if d := h.entries[healthKey(c)].until.Sub(now); d != 2*time.Minute {
		t.Fatalf("zero resetDelay fallback cooldown = %v, want max 2m", d)
	}
	// Reset delay above quotaMax is capped.
	h.failQuota(c, http.StatusTooManyRequests, 10*time.Hour)
	if d := h.entries[healthKey(c)].until.Sub(now); d != time.Hour {
		t.Fatalf("capped quota cooldown = %v, want 1h", d)
	}
	// A normal failure replaces the quota reason with the upstream_error class.
	h.fail(c, http.StatusInternalServerError, "")
	if snap := h.snapshot(); len(snap) != 1 || snap[0].Reason != upstreamErrorReason || !snap[0].Cooling {
		t.Fatalf("snapshot after normal fail = %+v", snap)
	}
	// Expired cooldowns keep cooling=false and clear the stale reason.
	now = now.Add(time.Hour)
	if snap := h.snapshot(); len(snap) != 1 || snap[0].Cooling || snap[0].Reason != "" || snap[0].CoolingUntil != "" {
		t.Fatalf("snapshot after expiry = %+v", snap)
	}
	var nilHealth *candidateHealth
	if snap := nilHealth.snapshot(); len(snap) != 0 {
		t.Fatalf("nil health snapshot = %+v", snap)
	}
	for _, status := range []int{400, 404, 413, 422} {
		if !isModelCapabilityStatus(status) {
			t.Fatalf("status %d must be capability status", status)
		}
	}
	if isModelCapabilityStatus(500) {
		t.Fatal("500 must not be a capability status")
	}
}
