package proxy

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

const recentRequestLimit = 50

// counters holds cumulative in-memory request metrics for one alias or provider.
// All fields stay comparable so tests can compare a zero counters value.
type counters struct {
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	Attempts         int64   `json:"attempts"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
	RateLimits       int64   `json:"rate_limits"`
	TTFTSumMS        int64   `json:"ttft_ms_sum"`
	TTFTCount        int64   `json:"ttft_count"`
	BadToolJSON      int64   `json:"bad_tool_json"`
	UnexpectedCost   int64   `json:"unexpected_cost"`
	QuotaExhausted   int64   `json:"quota_exhausted"`
	StreamBreaks     int64   `json:"stream_breaks"`
}

type recentRequest struct {
	TS               string  `json:"ts"`
	RequestID        string  `json:"request_id"`
	Alias            string  `json:"alias"`
	Provider         string  `json:"provider,omitempty"`
	Model            string  `json:"model,omitempty"`
	Attempts         int     `json:"attempts"`
	Status           int     `json:"status"`
	ErrorCode        string  `json:"error_code,omitempty"`
	TTFTMS           int64   `json:"ttft_ms"`
	DurationMS       int64   `json:"duration_ms"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
	Route            string  `json:"route"`
	StreamBreak      bool    `json:"stream_break,omitempty"`
}

type unexpectedCostStats struct {
	Count      int64   `json:"count"`
	TotalValue float64 `json:"total_reported_value"`
}

type keyPoolInfo struct {
	Total   int `json:"total"`
	Cooling int `json:"cooling"`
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

	badToolJSONTotal    int64
	unexpectedCost      unexpectedCostStats
	quotaExhaustedTotal int64
	streamBreaksTotal   int64
}

func newStatsTracker(cfg *config.Config, now time.Time) *statsTracker {
	t := &statsTracker{
		started:   now,
		aliases:   map[string]*counters{},
		providers: map[string]*counters{},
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

func (t *statsTracker) recordStreamBreak(alias, provider string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.aliasCounterLocked(alias).StreamBreaks++
	t.providerCounterLocked(provider).StreamBreaks++
	t.streamBreaksTotal++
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
	UptimeSec           int64                           `json:"uptime_sec"`
	Version             string                          `json:"version,omitempty"`
	StartedAt           string                          `json:"started_at"`
	ConfigLoadedAt      string                          `json:"config_loaded_at"`
	Budget              budget.Status                   `json:"budget"`
	NamedBudgets        map[string]budget.Status        `json:"named_budgets,omitempty"`
	Aliases             map[string]counters             `json:"aliases"`
	Providers           map[string]counters             `json:"providers"`
	Cooldowns           []cooldownInfo                  `json:"cooldowns"`
	RecentRequests      []recentRequest                 `json:"recent_requests"`
	UnexpectedCost      unexpectedCostStats             `json:"unexpected_cost"`
	BadToolJSONTotal    int64                           `json:"bad_tool_json_total"`
	QuotaExhaustedTotal int64                           `json:"quota_exhausted_total"`
	StreamBreaksTotal   int64                           `json:"stream_breaks_total"`
	ProviderKeys        map[string]keyPoolInfo          `json:"provider_keys,omitempty"`
	ProviderCooldowns   map[string]providerCooldownInfo `json:"provider_cooldowns,omitempty"`
	ProviderUsage       map[string]providerQuotaInfo    `json:"provider_usage,omitempty"`
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if !s.observabilityAllowed(w, r, "stats") {
		return
	}
	st := s.currentState()
	aliases, providers, recent, unexpected, badTool, quota, uptime, streamBreaks := s.stats.snapshot()
	keys := s.keyPoolSnapshot(st.cfg)
	h := s.getHealth()
	writeJSON(w, http.StatusOK, statsResponse{
		UptimeSec:           uptime,
		Version:             Version,
		StartedAt:           s.stats.started.UTC().Format(time.RFC3339),
		ConfigLoadedAt:      st.loadedAt.UTC().Format(time.RFC3339),
		Budget:              s.guard.Status(),
		NamedBudgets:        s.guard.NamedStatuses(),
		Aliases:             aliases,
		Providers:           providers,
		Cooldowns:           h.snapshot(),
		RecentRequests:      recent,
		UnexpectedCost:      unexpected,
		BadToolJSONTotal:    badTool,
		QuotaExhaustedTotal: quota,
		StreamBreaksTotal:   streamBreaks,
		ProviderKeys:        keys,
		ProviderCooldowns:   h.providerCooldownSnapshot(),
		ProviderUsage:       s.providerUsageSnapshot(st.cfg),
	})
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
