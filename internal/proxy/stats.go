package proxy

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

const recentRequestLimit = 50

var streamBreakCauseNames = []string{"client_cancel", "upstream_eof", "upstream_reset", "idle_timeout", "write_error", "other"}

// counters holds cumulative in-memory request metrics for one alias or provider.
// All fields stay comparable so tests can compare a zero counters value.
type counters struct {
	Requests           int64   `json:"requests"`
	Errors             int64   `json:"errors"`
	Attempts           int64   `json:"attempts"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTokens   int64   `json:"completion_tokens"`
	CachedPromptTokens int64   `json:"cached_prompt_tokens"`
	Cost               float64 `json:"cost"`
	RateLimits         int64   `json:"rate_limits"`
	TTFTSumMS          int64   `json:"ttft_ms_sum"`
	TTFTCount          int64   `json:"ttft_count"`
	BadToolJSON        int64   `json:"bad_tool_json"`
	BadToolDelta       int64   `json:"bad_tool_delta"`
	UnexpectedCost     int64   `json:"unexpected_cost"`
	QuotaExhausted     int64   `json:"quota_exhausted"`
	StreamBreaks       int64   `json:"stream_breaks"`
	ClientCancels      int64   `json:"client_cancels"`
	PolicyBlocked      int64   `json:"policy_blocked,omitempty"`
	CancelledCost      float64 `json:"cancelled_cost,omitempty"`
}

type recentRequest struct {
	TS                 string  `json:"ts"`
	RequestID          string  `json:"request_id"`
	Alias              string  `json:"alias"`
	Provider           string  `json:"provider,omitempty"`
	Model              string  `json:"model,omitempty"`
	Attempts           int     `json:"attempts"`
	Status             int     `json:"status"`
	ErrorCode          string  `json:"error_code,omitempty"`
	TTFTMS             int64   `json:"ttft_ms"`
	DurationMS         int64   `json:"duration_ms"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTokens   int64   `json:"completion_tokens"`
	CachedPromptTokens int64   `json:"cached_prompt_tokens,omitempty"`
	FreshPromptTokens  int64   `json:"fresh_prompt_tokens,omitempty"`
	Cost               float64 `json:"cost"`
	Route              string  `json:"route"`
	StreamBreak        bool    `json:"stream_break,omitempty"`
	StreamBreakCause   string  `json:"stream_break_cause,omitempty"`
	BadToolDelta       int     `json:"bad_tool_delta,omitempty"`
}

type unexpectedCostStats struct {
	Count      int64   `json:"count"`
	TotalValue float64 `json:"total_reported_value"`
}

type keyPoolInfo struct {
	Total   int `json:"total"`
	Cooling int `json:"cooling"`
}

type keyUsageCounters struct {
	Attempts         int64   `json:"attempts"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
}

type keyUsageReport struct {
	Day  string                      `json:"day"`
	Keys map[string]keyUsageCounters `json:"keys"`
}

// statsTracker keeps process-local counters for GET /stats. The budget ledger
// is never duplicated here; /stats reads it from the Guard on every call.
type statsTracker struct {
	mu        sync.Mutex // protects all fields below
	started   time.Time
	aliases   map[string]*counters
	providers map[string]*counters

	recent     [recentRequestLimit]recentRequest
	recentNext int
	recentLen  int

	badToolJSONTotal        int64
	badToolDeltaTotal       int64
	unexpectedCost          unexpectedCostStats
	quotaExhaustedTotal     int64
	streamBreaksTotal       int64
	streamBreakCauses       map[string]int64
	clientCancelsTotal      int64
	cachedPromptTokensTotal int64
	stickySources           map[string]int64
	reloads                 map[string]int64
	keyUsageDay             string
	keyUsage                map[string]map[string]keyUsageCounters
	policyBlockedTotal      int64
	cancelledCostTotal      float64
	lastReloadError         string
	lastReloadAt            time.Time
}

type statsExtras struct {
	StreamBreakCauses       map[string]int64
	StickySources           map[string]int64
	Reloads                 map[string]int64
	LastReloadError         string
	LastReloadAt            time.Time
	ClientCancelsTotal      int64
	CachedPromptTokensTotal int64
	BadToolDeltaTotal       int64
	PolicyBlockedTotal      int64
	CancelledCostTotal      float64
}

type reloadSummary struct {
	LastError string `json:"last_error,omitempty"`
	LastAt    string `json:"last_at,omitempty"`
}

func newStatsTracker(cfg *config.Config, now time.Time) *statsTracker {
	t := &statsTracker{
		started:           now,
		aliases:           map[string]*counters{},
		providers:         map[string]*counters{},
		streamBreakCauses: map[string]int64{},
		stickySources:     map[string]int64{},
		reloads:           map[string]int64{},
		keyUsage:          map[string]map[string]keyUsageCounters{},
		keyUsageDay:       now.UTC().Format("2006-01-02"),
	}
	for name := range cfg.Aliases {
		t.aliases[name] = &counters{}
	}
	for name := range cfg.Providers {
		t.providers[name] = &counters{}
	}
	return t
}

// aliasCounterLocked and providerCounterLocked require t.mu to be held.
func (t *statsTracker) aliasCounterLocked(name string) *counters {
	c := t.aliases[name]
	if c == nil {
		c = &counters{}
		t.aliases[name] = c
	}
	return c
}

func (t *statsTracker) providerCounterLocked(name string) *counters {
	c := t.providers[name]
	if c == nil {
		c = &counters{}
		t.providers[name] = c
	}
	return c
}

func (t *statsTracker) recentLocked() []recentRequest {
	out := make([]recentRequest, 0, t.recentLen)
	for i := 0; i < t.recentLen; i++ {
		idx := (t.recentNext - 1 - i + recentRequestLimit) % recentRequestLimit
		out = append(out, t.recent[idx])
	}
	return out
}

func (t *statsTracker) recordRecent(e recentRequest) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recent[t.recentNext] = e
	t.recentNext = (t.recentNext + 1) % recentRequestLimit
	if t.recentLen < recentRequestLimit {
		t.recentLen++
	}
}

// recordRequestDetail records one resolved alias request and its final outcome.
// Attempt and provider usage are recorded separately per candidate attempt.
func (t *statsTracker) recordRequestDetail(alias string, attempts int, success bool, status int, errorCode string, promptTokens, completionTokens int, cost float64, ttftMS int64, badToolJSON int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.aliasCounterLocked(alias)
	c.Requests++
	c.Attempts += int64(attempts)
	if errorCode == "budget_exhausted" || errorCode == "payment_required" {
		c.PolicyBlocked++
		t.policyBlockedTotal++
	}
	if status == http.StatusTooManyRequests {
		c.RateLimits++
	}
	if ttftMS > 0 {
		c.TTFTSumMS += ttftMS
		c.TTFTCount++
	}
	if badToolJSON > 0 {
		c.BadToolJSON += int64(badToolJSON)
		t.badToolJSONTotal += int64(badToolJSON)
	}
	if !success {
		c.Errors++
		return
	}
	c.PromptTokens += int64(promptTokens)
	c.CompletionTokens += int64(completionTokens)
	c.Cost += cost
}

func (t *statsTracker) recordAttempt(provider string, success bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.providerCounterLocked(provider)
	c.Attempts++
	if success {
		c.Requests++
	} else {
		c.Errors++
	}
}

func (t *statsTracker) keyUsageProviderLocked(provider string, now time.Time) map[string]keyUsageCounters {
	day := now.UTC().Format("2006-01-02")
	if t.keyUsageDay != day {
		t.keyUsageDay = day
		t.keyUsage = map[string]map[string]keyUsageCounters{}
	}
	keys := t.keyUsage[provider]
	if keys == nil {
		keys = map[string]keyUsageCounters{}
		t.keyUsage[provider] = keys
	}
	return keys
}

// recordKeyAttempt counts one upstream attempt against a provider key index.
// Key values and hashes never enter the counters or /stats.
func (t *statsTracker) recordKeyAttempt(provider string, keyIdx int, success bool) {
	if provider == "" || keyIdx < 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	keys := t.keyUsageProviderLocked(provider, time.Now())
	slot := strconv.Itoa(keyIdx)
	c := keys[slot]
	c.Attempts++
	if success {
		c.Requests++
	} else {
		c.Errors++
	}
	keys[slot] = c
}

// recordKeyUsage attributes successful request tokens and cost to the key that
// served it, resetting counters on the UTC day boundary.
func (t *statsTracker) recordKeyUsage(provider string, keyIdx int, promptTokens, completionTokens int, cost float64) {
	if provider == "" || keyIdx < 0 || (promptTokens <= 0 && completionTokens <= 0 && cost <= 0) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	keys := t.keyUsageProviderLocked(provider, time.Now())
	slot := strconv.Itoa(keyIdx)
	c := keys[slot]
	c.PromptTokens += int64(promptTokens)
	c.CompletionTokens += int64(completionTokens)
	c.Cost += cost
	keys[slot] = c
}

func (t *statsTracker) snapshotKeyUsage() map[string]keyUsageReport {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.keyUsageDay != time.Now().UTC().Format("2006-01-02") || len(t.keyUsage) == 0 {
		return nil
	}
	out := make(map[string]keyUsageReport, len(t.keyUsage))
	for provider, keys := range t.keyUsage {
		if len(keys) == 0 {
			continue
		}
		cp := make(map[string]keyUsageCounters, len(keys))
		for slot, c := range keys {
			cp[slot] = c
		}
		out[provider] = keyUsageReport{Day: t.keyUsageDay, Keys: cp}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (t *statsTracker) recordProviderUsage(provider string, promptTokens, completionTokens int, cost float64) {
	if provider == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.providerCounterLocked(provider)
	c.PromptTokens += int64(promptTokens)
	c.CompletionTokens += int64(completionTokens)
	c.Cost += cost
}

func (t *statsTracker) recordProviderTTFT(provider string, ttftMS int64) {
	if provider == "" || ttftMS <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.providerCounterLocked(provider)
	c.TTFTSumMS += ttftMS
	c.TTFTCount++
}

func (t *statsTracker) recordBadToolJSON(alias, provider string, count int) {
	if count <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).BadToolJSON += int64(count)
	t.providerCounterLocked(provider).BadToolJSON += int64(count)
	t.badToolJSONTotal += int64(count)
}

func (t *statsTracker) recordBadToolDelta(alias, provider string, count int) {
	if count <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).BadToolDelta += int64(count)
	t.providerCounterLocked(provider).BadToolDelta += int64(count)
	t.badToolDeltaTotal += int64(count)
}

func (t *statsTracker) recordUnexpectedCost(alias, provider string, amount float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).UnexpectedCost++
	t.providerCounterLocked(provider).UnexpectedCost++
	t.unexpectedCost.Count++
	t.unexpectedCost.TotalValue += amount
}

func (t *statsTracker) recordQuotaExhausted(provider string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.providerCounterLocked(provider).QuotaExhausted++
	t.quotaExhaustedTotal++
}

func (t *statsTracker) recordStreamBreak(alias, provider, cause string) {
	if cause == "" || cause == "client_cancel" {
		cause = "other"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).StreamBreaks++
	t.providerCounterLocked(provider).StreamBreaks++
	t.streamBreaksTotal++
	t.streamBreakCauses[cause]++
}

// recordClientCancel counts a client-initiated stream cancellation separately
// from upstream stream breaks so dashboards can ignore normal client stops.
func (t *statsTracker) recordClientCancel(alias, provider string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).ClientCancels++
	if provider != "" {
		t.providerCounterLocked(provider).ClientCancels++
	}
	t.clientCancelsTotal++
	t.streamBreakCauses["client_cancel"]++
}

func (t *statsTracker) recordCachedTokens(alias, provider string, tokens int) {
	if tokens <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	count := int64(tokens)
	t.aliasCounterLocked(alias).CachedPromptTokens += count
	if provider != "" {
		t.providerCounterLocked(provider).CachedPromptTokens += count
	}
	t.cachedPromptTokensTotal += count
}

func (t *statsTracker) recordCancelledCost(alias, provider string, cost float64) {
	if cost <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).CancelledCost += cost
	if provider != "" {
		t.providerCounterLocked(provider).CancelledCost += cost
	}
	t.cancelledCostTotal += cost
}

func (t *statsTracker) recordStickySource(source string) {
	if source == "" || source == "disabled" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stickySources[source]++
}

func (t *statsTracker) recordReload(result, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reloads[result]++
	t.lastReloadAt = time.Now().UTC()
	switch result {
	case "rejected":
		t.lastReloadError = errMsg
	case "ok":
		t.lastReloadError = ""
	}
}

func (t *statsTracker) snapshotExtras() statsExtras {
	t.mu.Lock()
	defer t.mu.Unlock()
	causes := make(map[string]int64, len(t.streamBreakCauses))
	for k, v := range t.streamBreakCauses {
		causes[k] = v
	}
	sticky := make(map[string]int64, len(t.stickySources))
	for k, v := range t.stickySources {
		sticky[k] = v
	}
	reloads := make(map[string]int64, len(t.reloads))
	for k, v := range t.reloads {
		reloads[k] = v
	}
	return statsExtras{
		StreamBreakCauses:       causes,
		StickySources:           sticky,
		Reloads:                 reloads,
		LastReloadError:         t.lastReloadError,
		LastReloadAt:            t.lastReloadAt,
		ClientCancelsTotal:      t.clientCancelsTotal,
		CachedPromptTokensTotal: t.cachedPromptTokensTotal,
		BadToolDeltaTotal:       t.badToolDeltaTotal,
		PolicyBlockedTotal:      t.policyBlockedTotal,
		CancelledCostTotal:      t.cancelledCostTotal,
	}
}

func (t *statsTracker) providerP2CStats() map[string]p2cProviderStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]p2cProviderStats, len(t.providers))
	for name, c := range t.providers {
		st := p2cProviderStats{attempts: c.Attempts}
		if c.Attempts > 0 {
			st.success = float64(c.Requests) / float64(c.Attempts)
		}
		if c.TTFTCount > 0 {
			st.ttft = float64(c.TTFTSumMS) / float64(c.TTFTCount)
			st.hasTTFT = true
		}
		out[name] = st
	}
	return out
}

func (t *statsTracker) providerAverageTTFT() map[string]float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]float64, len(t.providers))
	for name, c := range t.providers {
		if c.TTFTCount > 0 {
			out[name] = float64(c.TTFTSumMS) / float64(c.TTFTCount)
		}
	}
	return out
}

func (t *statsTracker) snapshot() (map[string]counters, map[string]counters, []recentRequest, unexpectedCostStats, int64, int64, int64, int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	aliases := make(map[string]counters, len(t.aliases))
	for name, c := range t.aliases {
		aliases[name] = *c
	}
	providers := make(map[string]counters, len(t.providers))
	for name, c := range t.providers {
		providers[name] = *c
	}
	uptime := int64(time.Since(t.started).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	return aliases, providers, t.recentLocked(), t.unexpectedCost, t.badToolJSONTotal, t.quotaExhaustedTotal, uptime, t.streamBreaksTotal
}

type statsResponse struct {
	UptimeSec               int64                           `json:"uptime_sec"`
	Version                 string                          `json:"version,omitempty"`
	StartedAt               string                          `json:"started_at"`
	ConfigLoadedAt          string                          `json:"config_loaded_at"`
	Budget                  budget.Status                   `json:"budget"`
	NamedBudgets            map[string]budget.Status        `json:"named_budgets,omitempty"`
	Aliases                 map[string]counters             `json:"aliases"`
	Providers               map[string]counters             `json:"providers"`
	Cooldowns               []cooldownInfo                  `json:"cooldowns"`
	RecentRequests          []recentRequest                 `json:"recent_requests"`
	UnexpectedCost          unexpectedCostStats             `json:"unexpected_cost"`
	BadToolJSONTotal        int64                           `json:"bad_tool_json_total"`
	BadToolDeltaTotal       int64                           `json:"bad_tool_delta_total"`
	QuotaExhaustedTotal     int64                           `json:"quota_exhausted_total"`
	StreamBreaksTotal       int64                           `json:"stream_breaks_total"`
	ProviderKeys            map[string]keyPoolInfo          `json:"provider_keys,omitempty"`
	KeyUsage                map[string]keyUsageReport       `json:"key_usage,omitempty"`
	ProviderCooldowns       map[string]providerCooldownInfo `json:"provider_cooldowns,omitempty"`
	ProviderUsage           map[string]providerQuotaInfo    `json:"provider_usage,omitempty"`
	CachedPromptTokensTotal int64                           `json:"cached_prompt_tokens_total"`
	ClientCancelsTotal      int64                           `json:"client_cancels_total"`
	PolicyBlockedTotal      int64                           `json:"policy_blocked_total"`
	CancelledCostTotal      float64                         `json:"cancelled_cost_total"`
	StreamBreaksByCause     map[string]int64                `json:"stream_breaks_by_cause,omitempty"`
	StickySources           map[string]int64                `json:"sticky_source_counts,omitempty"`
	ConfigReloads           map[string]int64                `json:"config_reloads,omitempty"`
	LastReload              *reloadSummary                  `json:"last_reload,omitempty"`
	ProviderTop1            string                          `json:"provider_top1,omitempty"`
	ProviderTop1Share       float64                         `json:"provider_top1_share"`
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if !s.observabilityAllowed(w, r, "stats") {
		return
	}
	st := s.currentState()
	aliases, providers, recent, unexpected, badTool, quota, uptime, streamBreaks := s.stats.snapshot()
	extras := s.stats.snapshotExtras()
	keys := s.keyPoolSnapshot(st.cfg)
	h := s.getHealth()
	topProvider, topShare := providerTop1(providers)
	resp := statsResponse{
		UptimeSec:               uptime,
		Version:                 Version,
		StartedAt:               s.stats.started.UTC().Format(time.RFC3339),
		ConfigLoadedAt:          st.loadedAt.UTC().Format(time.RFC3339),
		Budget:                  s.guard.Status(),
		NamedBudgets:            s.guard.NamedStatuses(),
		Aliases:                 aliases,
		Providers:               providers,
		Cooldowns:               h.snapshot(),
		RecentRequests:          recent,
		UnexpectedCost:          unexpected,
		BadToolJSONTotal:        badTool,
		BadToolDeltaTotal:       extras.BadToolDeltaTotal,
		QuotaExhaustedTotal:     quota,
		StreamBreaksTotal:       streamBreaks,
		ProviderKeys:            keys,
		KeyUsage:                s.stats.snapshotKeyUsage(),
		ProviderCooldowns:       h.providerCooldownSnapshot(),
		ProviderUsage:           s.providerUsageSnapshot(st.cfg),
		CachedPromptTokensTotal: extras.CachedPromptTokensTotal,
		ClientCancelsTotal:      extras.ClientCancelsTotal,
		PolicyBlockedTotal:      extras.PolicyBlockedTotal,
		CancelledCostTotal:      extras.CancelledCostTotal,
		StreamBreaksByCause:     extras.StreamBreakCauses,
		StickySources:           extras.StickySources,
		ConfigReloads:           extras.Reloads,
		ProviderTop1:            topProvider,
		ProviderTop1Share:       topShare,
	}
	if !extras.LastReloadAt.IsZero() || extras.LastReloadError != "" {
		rs := &reloadSummary{LastError: extras.LastReloadError}
		if !extras.LastReloadAt.IsZero() {
			rs.LastAt = extras.LastReloadAt.UTC().Format(time.RFC3339)
		}
		resp.LastReload = rs
	}
	writeJSON(w, http.StatusOK, resp)
}

func providerTop1(providers map[string]counters) (string, float64) {
	var total int64
	var topName string
	var topCount int64
	for name, c := range providers {
		total += c.Requests
		if c.Requests > topCount || (c.Requests == topCount && c.Requests > 0 && (topName == "" || name < topName)) {
			topName, topCount = name, c.Requests
		}
	}
	if total == 0 || topName == "" {
		return "", 0
	}
	return topName, float64(topCount) / float64(total)
}

// observabilityAllowed applies the shared loopback/API-key gate for /stats and
// /metrics. Client bearer auth is already enforced by Handler when api_key is set.
func (s *Server) observabilityAllowed(w http.ResponseWriter, r *http.Request, op string) bool {
	requestID := w.Header().Get("X-Request-ID")
	if requestID == "" {
		requestID = newRequestID()
		w.Header().Set("X-Request-ID", requestID)
	}
	if s.currentCfg().Server.APIKey == "" && !isLoopbackRemote(r.RemoteAddr) {
		s.log.Warn(op+" denied", "op", op, "request_id", requestID, "status", http.StatusForbidden, "error_code", "forbidden")
		writeAPIError(w, http.StatusForbidden, "authentication_error", "forbidden",
			"/"+op+" requires loopback access or server.api_key auth")
		return false
	}
	return true
}

func isLoopbackRemote(remoteAddr string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
