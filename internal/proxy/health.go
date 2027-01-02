package proxy

import (
	crand "crypto/rand"
	"encoding/binary"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultHealthBaseCooldown = 30 * time.Second
	defaultHealthMaxCooldown  = 300 * time.Second
	defaultQuotaMaxCooldown   = 7 * 24 * time.Hour
	quotaExhaustedReason      = "quota_exhausted"
	rateLimitedReason         = "rate_limited"
	timeoutReason             = "timeout"
	capabilityReason          = "capability"
	upstreamErrorReason       = "upstream_error"
	keyInvalidReason          = "key_invalid"
	billingBlockedReason      = "billing_blocked"
)

type healthEntry struct {
	provider   string
	model      string
	failures   int
	until      time.Time
	lastStatus int
	reason     string
}

type providerCooldownEntry struct {
	provider   string
	failures   int
	until      time.Time
	lastStatus int
	reason     string
}

type cooldownInfo struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Failures      int    `json:"failures"`
	LastStatus    int    `json:"last_status"`
	Cooling       bool   `json:"cooling"`
	RetryAfterSec int    `json:"retry_after_sec"`
	Reason        string `json:"reason,omitempty"`
	CoolingUntil  string `json:"cooling_until,omitempty"`
}

type providerCooldownInfo struct {
	Reason        string `json:"reason"`
	LastStatus    int    `json:"last_status"`
	Failures      int    `json:"failures"`
	RetryAfterSec int    `json:"retry_after_sec"`
	CoolingUntil  string `json:"cooling_until,omitempty"`
}

type cooldownStatus struct {
	saw429        bool
	retryAfterSec int
}

// candidateHealth is a passive per provider/model circuit breaker for pool
// candidates. It is safe for concurrent use; now is injectable for tests.
type candidateHealth struct {
	mu               sync.Mutex
	entries          map[string]healthEntry
	providerCooldown map[string]providerCooldownEntry
	base             time.Duration
	max              time.Duration
	quotaMax         time.Duration
	rateLimit        time.Duration
	serverError      time.Duration
	network          time.Duration
	jitter           float64
	randFloat        func() float64
	now              func() time.Time
}

// healthOptions carries per-class cooldowns and jitter. Zero class values fall
// back to Base.
type healthOptions struct {
	Base        time.Duration
	Max         time.Duration
	QuotaMax    time.Duration
	RateLimit   time.Duration
	ServerError time.Duration
	Network     time.Duration
	Jitter      float64
}

func newCandidateHealth(base, max time.Duration) *candidateHealth {
	if base <= 0 {
		base = defaultHealthBaseCooldown
	}
	if max <= 0 {
		max = defaultHealthMaxCooldown
	}
	if max < base {
		max = base
	}
	return &candidateHealth{
		entries:          map[string]healthEntry{},
		providerCooldown: map[string]providerCooldownEntry{},
		base:             base,
		max:              max,
		quotaMax:         defaultQuotaMaxCooldown,
		randFloat:        randomFloat,
		now:              time.Now,
	}
}

func newCandidateHealthWithOptions(opts healthOptions) *candidateHealth {
	h := newCandidateHealth(opts.Base, opts.Max)
	h.rateLimit = opts.RateLimit
	h.serverError = opts.ServerError
	h.network = opts.Network
	h.jitter = clampJitter(opts.Jitter)
	if opts.QuotaMax > 0 {
		h.quotaMax = opts.QuotaMax
		if h.quotaMax < h.max {
			h.quotaMax = h.max
		}
	}
	return h
}

func randomFloat() float64 {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return 0.5
	}
	return float64(binary.LittleEndian.Uint64(b[:])>>11) / (1 << 53)
}

func clampJitter(j float64) float64 {
	if math.IsNaN(j) || j < 0 {
		return 0
	}
	if j > 1 {
		return 1
	}
	return j
}

// SetPolicy updates cooldown policy in place, preserving active cooldowns.
func (h *candidateHealth) SetPolicy(opts healthOptions) {
	base := opts.Base
	if base <= 0 {
		base = defaultHealthBaseCooldown
	}
	max := opts.Max
	if max <= 0 {
		max = defaultHealthMaxCooldown
	}
	if max < base {
		max = base
	}
	quotaMax := opts.QuotaMax
	if quotaMax <= 0 {
		quotaMax = max
	}
	if quotaMax < max {
		quotaMax = max
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.base = base
	h.max = max
	h.quotaMax = quotaMax
	h.rateLimit = opts.RateLimit
	h.serverError = opts.ServerError
	h.network = opts.Network
	h.jitter = clampJitter(opts.Jitter)
}

func healthKey(c candidate) string {
	return c.provider + "\x00" + c.model
}

// filter removes candidates whose cooldown has not expired. A nil result means
// every supplied candidate is cooling down. Provider-wide quota/key cooldowns
// skip every model of that provider.
func (h *candidateHealth) filter(cands []candidate) []candidate {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleanupProviderLocked(now)
	available := make([]candidate, 0, len(cands))
	for _, c := range cands {
		if _, ok := h.providerCooldown[c.provider]; ok {
			continue
		}
		e, ok := h.entries[healthKey(c)]
		if !ok || !now.Before(e.until) {
			available = append(available, c)
		}
	}
	if len(available) == 0 {
		return nil
	}
	return available
}

// allCooling reports whether all candidates are cooling and how long until the
// earliest probe may run again.
func (h *candidateHealth) allCooling(cands []candidate) cooldownStatus {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleanupProviderLocked(now)
	var status cooldownStatus
	var earliest time.Time
	consider := func(lastStatus int, until time.Time) {
		if lastStatus == http.StatusTooManyRequests {
			status.saw429 = true
		}
		if now.Before(until) && (earliest.IsZero() || until.Before(earliest)) {
			earliest = until
		}
	}
	for _, c := range cands {
		if p, ok := h.providerCooldown[c.provider]; ok {
			consider(p.lastStatus, p.until)
		}
		if e, ok := h.entries[healthKey(c)]; ok {
			consider(e.lastStatus, e.until)
		}
	}
	if !earliest.IsZero() {
		sec := int(math.Ceil(earliest.Sub(now).Seconds()))
		if sec < 1 {
			sec = 1
		}
		status.retryAfterSec = sec
	}
	return status
}

func reasonForFailure(status int, class string) string {
	if class != "" {
		return class
	}
	switch status {
	case http.StatusTooManyRequests:
		return rateLimitedReason
	case http.StatusUnauthorized, http.StatusForbidden:
		return keyInvalidReason
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return capabilityReason
	case http.StatusRequestTimeout:
		return timeoutReason
	default:
		return upstreamErrorReason
	}
}

// fail records a failure and opens (or extends) the candidate's cooldown.
func (h *candidateHealth) fail(c candidate, status int, retryAfter string) {
	h.failWithClass(c, status, retryAfter, "")
}

// failWithClass records a failure with an explicit taxonomy class (for example
// timeout or upstream_error for pre-first-byte failures with status 0).
func (h *candidateHealth) failWithClass(c candidate, status int, retryAfter, class string) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	key := healthKey(c)
	e := h.entries[key]
	e.provider = c.provider
	e.model = c.model
	e.failures++
	e.lastStatus = status
	delay := h.backoffFrom(h.failureBase(status, class), e.failures)
	if status == http.StatusTooManyRequests {
		if ra := parseRetryAfter(retryAfter, now); ra > 0 {
			delay = ra
		} else {
			delay = h.applyJitter(delay)
		}
	} else {
		delay = h.applyJitter(delay)
	}
	if delay > h.max {
		delay = h.max
	}
	e.reason = reasonForFailure(status, class)
	e.until = now.Add(delay)
	h.entries[key] = e
}

// failureBase returns the first-failure cooldown for the failure class.
func (h *candidateHealth) failureBase(status int, class string) time.Duration {
	switch {
	case status == 0 || class == timeoutReason || status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		if h.network > 0 {
			return h.network
		}
	case status == http.StatusTooManyRequests:
		if h.rateLimit > 0 {
			return h.rateLimit
		}
	case status >= 500 && status <= 599:
		if h.serverError > 0 {
			return h.serverError
		}
	}
	return h.base
}

// applyJitter scales delay downward by a random fraction in [1-jitter, 1].
// Jitter 1 is full jitter [0, delay]; 0 disables it. Callers must hold h.mu.
func (h *candidateHealth) applyJitter(delay time.Duration) time.Duration {
	if delay <= 0 || h.jitter <= 0 {
		return delay
	}
	r := randomFloat()
	if h.randFloat != nil {
		r = h.randFloat()
	}
	if r < 0 {
		r = 0
	} else if r > 1 {
		r = 1
	}
	factor := 1 - h.jitter + h.jitter*r
	return time.Duration(float64(delay) * factor)
}

// failQuota opens a long cooldown (up to quotaMax) for a provider quota reset.
// A zero resetDelay falls back to the normal max cooldown. The cooldown applies
// to the whole provider until reset, not only to the failing model.
func (h *candidateHealth) failQuota(c candidate, status int, resetDelay time.Duration) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	key := healthKey(c)
	e := h.entries[key]
	e.provider = c.provider
	e.model = c.model
	e.failures++
	e.lastStatus = status
	e.reason = quotaExhaustedReason
	delay := resetDelay
	if delay <= 0 {
		// No reset hint: exponential canary backoff from max up to quotaMax,
		// so a dead account is probed once per growing window instead of on
		// every short cooldown cycle.
		delay = h.max
		for i := 1; i < e.failures && delay < h.quotaMax; i++ {
			delay *= 2
		}
	}
	if delay > h.quotaMax {
		delay = h.quotaMax
	}
	e.until = now.Add(delay)
	h.entries[key] = e
	pe := h.providerCooldown[c.provider]
	pe.provider = c.provider
	pe.failures++
	pe.lastStatus = status
	pe.reason = quotaExhaustedReason
	pe.until = e.until
	h.providerCooldown[c.provider] = pe
}

// failBilling opens a provider/candidate cooldown after an upstream billing
// error (402 insufficient credits/balance). The key is valid; the account needs
// attention, so retry after the normal cooldown ceiling rather than quota reset.
func (h *candidateHealth) failBilling(c candidate, status int, resetDelay time.Duration) {
	now := h.now()
	delay := resetDelay
	if delay <= 0 {
		delay = h.max
	}
	if delay > h.max {
		delay = h.max
	}
	until := now.Add(delay)
	h.mu.Lock()
	defer h.mu.Unlock()
	key := healthKey(c)
	e := h.entries[key]
	e.provider = c.provider
	e.model = c.model
	e.failures++
	e.lastStatus = status
	e.reason = billingBlockedReason
	e.until = until
	h.entries[key] = e
	pe := h.providerCooldown[c.provider]
	pe.provider = c.provider
	pe.failures++
	pe.lastStatus = status
	pe.reason = billingBlockedReason
	pe.until = until
	h.providerCooldown[c.provider] = pe
}

// failProvider opens a provider-wide cooldown (for example key_invalid).
func (h *candidateHealth) failProvider(provider string, status int, delay time.Duration, reason string) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if delay <= 0 {
		delay = h.max
	}
	if delay > h.max {
		delay = h.max
	}
	pe := h.providerCooldown[provider]
	pe.provider = provider
	pe.failures++
	pe.lastStatus = status
	pe.reason = reason
	pe.until = now.Add(delay)
	h.providerCooldown[provider] = pe
}

func (h *candidateHealth) cleanupProviderLocked(now time.Time) {
	for name, pe := range h.providerCooldown {
		if !now.Before(pe.until) {
			delete(h.providerCooldown, name)
		}
	}
}

// succeed closes the circuit and resets the failure streak.
func (h *candidateHealth) succeed(c candidate) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.entries, healthKey(c))
	if pe, ok := h.providerCooldown[c.provider]; ok && !h.now().Before(pe.until) {
		delete(h.providerCooldown, c.provider)
	}
}

func (h *candidateHealth) backoffFrom(base time.Duration, failures int) time.Duration {
	delay := base
	for i := 1; i < failures && delay < h.max; i++ {
		delay *= 2
	}
	if delay > h.max {
		delay = h.max
	}
	return delay
}

// parseRetryAfter accepts delta seconds or an HTTP date and returns a
// non-negative duration. Invalid values are ignored (zero).
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if sec, err := strconv.Atoi(value); err == nil {
		if sec <= 0 {
			return 0
		}
		return time.Duration(sec) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

func isCooldownStatus(status int) bool {
	return status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

// snapshot returns all tracked candidate states sorted by provider and model.
// Expired cooldowns remain visible with cooling=false and an empty reason until
// a success clears them.
func (h *candidateHealth) snapshot() []cooldownInfo {
	if h == nil {
		return []cooldownInfo{}
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleanupProviderLocked(now)
	out := make([]cooldownInfo, 0, len(h.entries))
	for _, e := range h.entries {
		info := cooldownInfo{
			Provider: e.provider, Model: e.model, Failures: e.failures, LastStatus: e.lastStatus,
		}
		if now.Before(e.until) {
			info.Cooling = true
			info.Reason = e.reason
			info.CoolingUntil = e.until.UTC().Format(time.RFC3339)
			sec := int(math.Ceil(e.until.Sub(now).Seconds()))
			if sec < 1 {
				sec = 1
			}
			info.RetryAfterSec = sec
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// providerCooldownSnapshot returns active provider-wide cooldowns (quota
// exhaustion, invalid keys) keyed by provider name.
func (h *candidateHealth) providerCooldownSnapshot() map[string]providerCooldownInfo {
	if h == nil {
		return nil
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleanupProviderLocked(now)
	if len(h.providerCooldown) == 0 {
		return nil
	}
	out := make(map[string]providerCooldownInfo, len(h.providerCooldown))
	for name, pe := range h.providerCooldown {
		sec := int(math.Ceil(pe.until.Sub(now).Seconds()))
		if sec < 1 {
			sec = 1
		}
		out[name] = providerCooldownInfo{
			Reason: pe.reason, LastStatus: pe.lastStatus, Failures: pe.failures,
			RetryAfterSec: sec, CoolingUntil: pe.until.UTC().Format(time.RFC3339),
		}
	}
	return out
}
