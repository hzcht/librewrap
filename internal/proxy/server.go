package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/netx"
)

const (
	maxRequestBodyBytes   = 16 << 20
	stickyKeyBytes        = 8
	maxStickyEntries      = 4096
	providerDeprioWindow  = 30 * time.Second
	streamBreakWindow     = 10 * time.Minute
	streamBreakThreshold  = 2
	defaultStreamIdleWait = 90 * time.Second
)

// Version is set by cmd/librewrap at startup and surfaced in /healthz and /stats.
var Version = "dev"

// serverState is an immutable snapshot swapped atomically on config reload.
type serverState struct {
	cfg      *config.Config
	clients  map[*config.Provider]*http.Client
	provSem  map[string]chan struct{}
	loadedAt time.Time
}

// Server is the OpenAI-compatible HTTP gateway over configured upstream providers.
type Server struct {
	cfg    *config.Config // kept in sync with state.cfg for in-process test inspection
	guard  *budget.Guard
	log    *slog.Logger
	client *http.Client // fallback for providers without a dedicated client
	state  atomic.Pointer[serverState]

	clock         func() time.Time // injectable time source for quota/load windows
	reloadMu      sync.Mutex       // serializes Reload
	reloadFn      func() (*config.Config, error)
	shutdownFn    func()
	stickySources sync.Map
	healthMu      sync.RWMutex
	health        *candidateHealth // nil when pool_health is disabled

	stickyMu sync.Mutex // protects sticky
	sticky   map[string]stickyEntry

	rrMu sync.Mutex // protects rr
	rr   map[string]int

	keysMu      sync.Mutex // protects keyRR, keyCooldown, provider429
	keyRR       map[string]int
	keyCooldown map[string]time.Time
	provider429 map[string]time.Time

	breakMu      sync.Mutex // protects streamBreaks
	streamBreaks map[string][]time.Time

	stateDirty  atomic.Bool
	stateSaveMu sync.Mutex // serializes FlushState

	rateMu    sync.Mutex // protects rateHints
	rateHints map[string]rateHint

	quotaMu      sync.Mutex // protects quotaStates and load counters
	quotaStates  map[string]*providerQuotaState
	loadDay      string
	providerLoad map[string]int64
	modelLoad    map[string]int64

	stats *statsTracker
}

type rateHint struct {
	Remaining string
	Reset     string
}

type stickyEntry struct {
	ref      string
	expires  time.Time
	hashes   map[string]struct{}
	lastUser string
}

type candidate struct {
	provider string
	model    string
}

// New creates a proxy server. cfg and guard must be non-nil; a nil logger
// falls back to slog.Default.
func New(cfg *config.Config, guard *budget.Guard, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	now := time.Now()
	headerTimeout := time.Duration(cfg.Server.FirstTokenTimeoutSec) * time.Second
	clients := buildClients(cfg, headerTimeout)
	var health *candidateHealth
	if cfg.PoolHealth.IsEnabled() {
		health = newCandidateHealthWithOptions(healthOptionsFromConfig(cfg))
	}
	s := &Server{
		cfg:          cfg,
		guard:        guard,
		log:          logger,
		client:       &http.Client{Transport: netx.Transport("", headerTimeout)},
		sticky:       map[string]stickyEntry{},
		rr:           map[string]int{},
		keyRR:        map[string]int{},
		keyCooldown:  map[string]time.Time{},
		provider429:  map[string]time.Time{},
		streamBreaks: map[string][]time.Time{},
		clock:        time.Now,
		quotaStates:  map[string]*providerQuotaState{},
		rateHints:    map[string]rateHint{},
		providerLoad: map[string]int64{},
		modelLoad:    map[string]int64{},
		health:       health,
		stats:        newStatsTracker(cfg, now),
	}
	s.state.Store(&serverState{cfg: cfg, clients: clients, provSem: buildSemaphores(cfg), loadedAt: now})
	if cfg.Server.StateFile != "" {
		s.loadStateFrom(cfg.Server.StateFile, now)
	}
	return s
}

func healthOptionsFromConfig(cfg *config.Config) healthOptions {
	ph := cfg.PoolHealth
	return healthOptions{
		Base:        time.Duration(ph.BaseCooldownSec) * time.Second,
		Max:         time.Duration(ph.MaxCooldownSec) * time.Second,
		QuotaMax:    defaultQuotaMaxCooldown,
		RateLimit:   time.Duration(ph.RateLimitCooldownSec) * time.Second,
		ServerError: time.Duration(ph.ServerErrorCooldownSec) * time.Second,
		Network:     time.Duration(ph.NetworkCooldownSec) * time.Second,
		Jitter:      ph.JitterFraction(),
	}
}

func buildClients(cfg *config.Config, headerTimeout time.Duration) map[*config.Provider]*http.Client {
	clients := make(map[*config.Provider]*http.Client, len(cfg.Providers))
	for _, prov := range cfg.Providers {
		if prov == nil {
			continue
		}
		clients[prov] = &http.Client{Transport: netx.Transport(cfg.ProxyFor(prov), headerTimeout)}
	}
	return clients
}

func buildSemaphores(cfg *config.Config) map[string]chan struct{} {
	sems := make(map[string]chan struct{}, len(cfg.Providers))
	for name, prov := range cfg.Providers {
		if prov != nil && prov.MaxInFlight > 0 {
			sems[name] = make(chan struct{}, prov.MaxInFlight)
		}
	}
	return sems
}

func (s *Server) currentState() *serverState {
	return s.state.Load()
}

func (s *Server) currentCfg() *config.Config {
	return s.currentState().cfg
}

func (s *Server) getHealth() *candidateHealth {
	s.healthMu.RLock()
	defer s.healthMu.RUnlock()
	return s.health
}

func (s *Server) setHealth(h *candidateHealth) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.health = h
}

func (s *Server) clientFor(prov *config.Provider) *http.Client {
	if c := s.currentState().clients[prov]; c != nil {
		return c
	}
	return s.client
}

// SetReloadLoader wires a config loader for POST /admin/reload.
func (s *Server) SetReloadLoader(fn func() (*config.Config, error)) {
	s.reloadFn = fn
}

// SetShutdownHook wires a graceful shutdown callback for POST /admin/shutdown.
func (s *Server) SetShutdownHook(fn func()) {
	s.shutdownFn = fn
}

// Reload atomically replaces config and clients while preserving cooldowns,
// sticky sessions and the budget Guard. Listen address, ledger path and currency
// require a process restart.
func (s *Server) Reload(newCfg *config.Config) error {
	if newCfg == nil {
		err := fmt.Errorf("reload config is nil")
		s.stats.recordReload("rejected", err.Error())
		return err
	}
	old := s.currentCfg()
	if old.Server.Listen != newCfg.Server.Listen {
		err := fmt.Errorf("server.listen cannot be changed without restart")
		s.stats.recordReload("rejected", err.Error())
		return err
	}
	if old.BudgetGuard.StoragePath != newCfg.BudgetGuard.StoragePath ||
		old.BudgetGuard.Currency != newCfg.BudgetGuard.Currency {
		err := fmt.Errorf("budget_guard.storage_path and currency cannot be changed without restart")
		s.stats.recordReload("rejected", err.Error())
		return err
	}
	if old.Server.StateFile != newCfg.Server.StateFile {
		err := fmt.Errorf("server.state_file cannot be changed without restart")
		s.stats.recordReload("rejected", err.Error())
		return err
	}
	changed := changedSections(old, newCfg)
	if len(changed) == 0 {
		s.stats.recordReload("skipped", "")
		s.log.Info("config reload skipped", "op", "reload", "reason", "no_changes")
		return nil
	}
	now := time.Now()
	headerTimeout := time.Duration(newCfg.Server.FirstTokenTimeoutSec) * time.Second
	st := &serverState{
		cfg:      newCfg,
		clients:  buildClients(newCfg, headerTimeout),
		provSem:  buildSemaphores(newCfg),
		loadedAt: now,
	}
	h := s.getHealth()
	if newCfg.PoolHealth.IsEnabled() {
		if h != nil {
			h.SetPolicy(healthOptionsFromConfig(newCfg))
		} else {
			h = newCandidateHealthWithOptions(healthOptionsFromConfig(newCfg))
			s.setHealth(h)
		}
	} else if h != nil {
		s.setHealth(nil)
	}
	s.guard.UpdateLimits(newCfg.BudgetGuard.Limits.Daily, newCfg.BudgetGuard.Limits.Monthly)
	s.guard.SetDayBoundary(newCfg.BudgetGuard.DayBoundary)
	s.guard.SetBudgets(newCfg.BudgetGuard.BudgetConfigs())
	s.reloadMu.Lock()
	s.state.Store(st)
	s.cfg = newCfg
	s.reloadMu.Unlock()
	s.stats.recordReload("ok", "")
	s.log.Info("config reloaded", "op", "reload", "config_loaded_at", now.UTC().Format(time.RFC3339), "changed", strings.Join(changed, ","))
	return nil
}

// RecordReloadError records a config reload rejection that happened before
// Reload (for example YAML parse or validation failure in a watcher/admin path).
func (s *Server) RecordReloadError(err error) {
	if err == nil {
		return
	}
	s.stats.recordReload("rejected", err.Error())
}

// changedSections lists top-level config sections that differ between old and
// next. It compares in memory only and never logs config values or secrets.
func changedSections(old, next *config.Config) []string {
	type section struct {
		name     string
		old, new any
	}
	sections := []section{
		{"server", old.Server, next.Server},
		{"proxy", old.Proxy, next.Proxy},
		{"logging", old.Logging, next.Logging},
		{"budget_guard", old.BudgetGuard, next.BudgetGuard},
		{"usage_fallback", old.UsageFallback, next.UsageFallback},
		{"pool_health", old.PoolHealth, next.PoolHealth},
		{"providers", old.Providers, next.Providers},
		{"aliases", old.Aliases, next.Aliases},
	}
	var changed []string
	if old.Version != next.Version {
		changed = append(changed, "version")
	}
	for _, s := range sections {
		if !reflect.DeepEqual(s.old, s.new) {
			changed = append(changed, s.name)
		}
	}
	return changed
}

// noteStreamBreak records a non-client mid-stream failure for a pool candidate
// and cools it down after streamBreakThreshold breaks within streamBreakWindow.
func (s *Server) noteStreamBreak(alias *config.Alias, cand candidate, class string) {
	if alias.Type != "pool" {
		return
	}
	now := time.Now()
	key := healthKey(cand)
	s.breakMu.Lock()
	list := s.streamBreaks[key]
	kept := list[:0]
	for _, t := range list {
		if now.Sub(t) < streamBreakWindow {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	if len(kept) >= streamBreakThreshold {
		delete(s.streamBreaks, key)
		if h := s.getHealth(); h != nil {
			h.failWithClass(cand, 0, "", class)
		}
	} else {
		s.streamBreaks[key] = kept
	}
	s.markStateDirty()
	s.breakMu.Unlock()
}

// Handler returns the HTTP routes: /healthz, /v1/models, /v1/chat/completions,
// /stats, /metrics, /admin/reload and /admin/shutdown. Client auth is applied to
// all routes except /healthz when server.api_key is set; admin, /stats and
// /metrics also require loopback when no key is set.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	mux.HandleFunc("GET /stats", s.handleStats)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("POST /admin/reload", s.handleAdminReload)
	mux.HandleFunc("POST /admin/shutdown", s.handleAdminShutdown)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := newRequestID()
		w.Header().Set("X-Request-ID", requestID)
		if r.URL.Path == "/healthz" {
			mux.ServeHTTP(w, r)
			return
		}
		apiKey := s.currentCfg().Server.APIKey
		if apiKey != "" {
			got := ""
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				got = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(apiKey)) != 1 {
				s.log.Warn("request denied", "op", "auth", "request_id", requestID,
					"status", http.StatusUnauthorized, "error_code", "invalid_api_key")
				writeAPIError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "invalid API key")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) handleAdminReload(w http.ResponseWriter, r *http.Request) {
	requestID := w.Header().Get("X-Request-ID")
	if s.currentCfg().Server.APIKey == "" && !isLoopbackRemote(r.RemoteAddr) {
		s.log.Warn("reload denied", "op", "reload", "request_id", requestID,
			"status", http.StatusForbidden, "error_code", "forbidden")
		writeAPIError(w, http.StatusForbidden, "authentication_error", "forbidden",
			"/admin/reload requires loopback access or server.api_key auth")
		return
	}
	if s.reloadFn == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "service_unavailable", "reload_unavailable", "config reload is not configured")
		return
	}
	newCfg, err := s.reloadFn()
	if err != nil {
		s.RecordReloadError(err)
		s.log.Warn("config reload rejected", "op", "reload", "request_id", requestID,
			"status", http.StatusBadRequest, "error_code", "config_reload_rejected", "error", err.Error())
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "config_reload_rejected", err.Error())
		return
	}
	if err := s.Reload(newCfg); err != nil {
		s.log.Warn("config reload rejected", "op", "reload", "request_id", requestID,
			"status", http.StatusBadRequest, "error_code", "config_reload_rejected", "error", err.Error())
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "config_reload_rejected", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"config_loaded_at": s.currentState().loadedAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleAdminShutdown(w http.ResponseWriter, r *http.Request) {
	requestID := w.Header().Get("X-Request-ID")
	if s.currentCfg().Server.APIKey == "" && !isLoopbackRemote(r.RemoteAddr) {
		s.log.Warn("shutdown denied", "op", "shutdown", "request_id", requestID,
			"status", http.StatusForbidden, "error_code", "forbidden")
		writeAPIError(w, http.StatusForbidden, "authentication_error", "forbidden",
			"/admin/shutdown requires loopback access or server.api_key auth")
		return
	}
	if s.shutdownFn == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "service_unavailable", "shutdown_unavailable", "shutdown hook is not configured")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "shutting_down"})
	go s.shutdownFn()
}

func (s *Server) nextRotation(aliasName string, n int) int {
	if n <= 1 {
		return 0
	}
	s.rrMu.Lock()
	defer s.rrMu.Unlock()
	start := s.rr[aliasName] % n
	s.rr[aliasName]++
	return start
}

func newRequestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// setLibrewrapHeaders attaches routing metadata before response headers are sent.
// Cost is the reserved upper-bound estimate, not the final committed charge.
func setLibrewrapHeaders(w http.ResponseWriter, chosen candidate, attempts int, cost float64) {
	if chosen.provider != "" {
		w.Header().Set("X-Librewrap-Provider", chosen.provider)
	}
	if chosen.model != "" {
		w.Header().Set("X-Librewrap-Model", chosen.model)
	}
	if attempts < 0 {
		attempts = 0
	}
	w.Header().Set("X-Librewrap-Attempts", strconv.Itoa(attempts))
	if cost < 0 {
		cost = 0
	}
	w.Header().Set("X-Librewrap-Cost", strconv.FormatFloat(cost, 'f', -1, 64))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"service":    "librewrap",
		"version":    Version,
		"started_at": s.stats.started.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	st := s.currentState()
	type modelObj struct {
		ID              string `json:"id"`
		Object          string `json:"object"`
		Created         int64  `json:"created"`
		OwnedBy         string `json:"owned_by"`
		ContextLength   int    `json:"context_length,omitempty"`
		MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
	}
	names := st.cfg.AliasNames()
	data := make([]modelObj, 0, len(names))
	for _, name := range names {
		ctxLen, maxOut := aliasLimits(st.cfg, st.cfg.Aliases[name])
		data = append(data, modelObj{
			ID: name, Object: "model", Created: 0, OwnedBy: "librewrap",
			ContextLength: ctxLen, MaxOutputTokens: maxOut,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":{"message":"failed to encode response","type":"internal_error"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// NOERR: the headers are already sent; a write failure has no further handling.
	_, _ = w.Write(body)
}

func writeAPIError(w http.ResponseWriter, status int, errType, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	})
}

func (s *Server) stickySessionKey(alias *config.Alias, r *http.Request, req map[string]any) (string, string) {
	if !alias.Sticky.Enabled {
		return "", "disabled"
	}
	headerName := alias.Sticky.Header
	if headerName != "" {
		if h := strings.TrimSpace(r.Header.Get(headerName)); h != "" {
			return "h:" + h, "header:" + headerName
		}
	}
	for _, key := range []string{"prompt_cache_key", "user"} {
		if v, ok := req[key].(string); ok && strings.TrimSpace(v) != "" {
			return "b:" + key + ":" + strings.TrimSpace(v), "body:" + key
		}
	}
	if meta, ok := req["metadata"].(map[string]any); ok {
		for _, key := range []string{"session_id", "conversation_id"} {
			if v, ok := meta[key].(string); ok && strings.TrimSpace(v) != "" {
				return "b:" + key + ":" + strings.TrimSpace(v), "body:metadata." + key
			}
		}
	}
	if !alias.Sticky.FallbackToClientHash {
		return "", "none"
	}
	if fp := conversationFingerprint(req); fp != "" {
		return fp, "fingerprint"
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	sum := sha256.Sum256([]byte(host + "|" + r.Header.Get("Authorization")))
	return "c:" + hex.EncodeToString(sum[:stickyKeyBytes]), "client_hash"
}

func (s *Server) pinnedRefFor(aliasName, sessionKey string, req map[string]any) string {
	if sessionKey == "" {
		return ""
	}
	mapKey := aliasName + "|" + sessionKey
	now := time.Now()
	s.stickyMu.Lock()
	defer s.stickyMu.Unlock()
	if e, ok := s.sticky[mapKey]; ok {
		if now.After(e.expires) {
			delete(s.sticky, mapKey)
			return ""
		}
		return e.ref
	}
	if req == nil {
		return ""
	}
	hashes, lastUser := messageHashes(req)
	for k, e := range s.sticky {
		aliasPart, _, found := strings.Cut(k, "|")
		if !found || aliasPart != aliasName {
			continue
		}
		if now.After(e.expires) {
			delete(s.sticky, k)
			continue
		}
		if lineageMatch(hashes, lastUser, e.hashes, e.lastUser) {
			e.expires = now.Add(time.Hour)
			if e.hashes == nil {
				e.hashes = map[string]struct{}{}
			}
			for h := range hashes {
				if len(e.hashes) < maxLineageHashes {
					e.hashes[h] = struct{}{}
				}
			}
			s.sticky[mapKey] = e
			return e.ref
		}
	}
	return ""
}

func (s *Server) pinWithLineage(aliasName, sessionKey, provider, model string, ttl time.Duration, req map[string]any) {
	if sessionKey == "" {
		return
	}
	mapKey := aliasName + "|" + sessionKey
	hashes, lastUser := messageHashes(req)
	s.stickyMu.Lock()
	defer s.stickyMu.Unlock()
	now := time.Now()
	for k, e := range s.sticky {
		if now.After(e.expires) {
			delete(s.sticky, k)
		}
	}
	if e, ok := s.sticky[mapKey]; ok {
		if hashes == nil {
			hashes = map[string]struct{}{}
		}
		for h := range e.hashes {
			if len(hashes) < maxLineageHashes {
				hashes[h] = struct{}{}
			}
		}
		if lastUser == "" {
			lastUser = e.lastUser
		}
	}
	for len(s.sticky) >= maxStickyEntries {
		var oldestKey string
		var oldest time.Time
		for k, e := range s.sticky {
			if oldestKey == "" || e.expires.Before(oldest) {
				oldestKey, oldest = k, e.expires
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.sticky, oldestKey)
	}
	s.sticky[mapKey] = stickyEntry{
		ref: provider + "\x00" + model, expires: now.Add(ttl),
		hashes: hashes, lastUser: lastUser,
	}
}

func keySlot(provider string, idx int) string {
	return provider + "#" + strconv.Itoa(idx)
}

// pickKey chooses the next non-cooling API key for a provider in round-robin
// order. Key values and hashes are never logged or exposed in /stats.
func (s *Server) pickKey(provider string, keys []string) (int, string, bool) {
	if len(keys) == 0 {
		return -1, "", false
	}
	now := time.Now()
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	start := s.keyRR[provider] % len(keys)
	for i := 0; i < len(keys); i++ {
		idx := (start + i) % len(keys)
		if until, ok := s.keyCooldown[keySlot(provider, idx)]; ok && now.Before(until) {
			continue
		}
		s.keyRR[provider] = (idx + 1) % len(keys)
		return idx, keys[idx], true
	}
	return -1, "", false
}

func (s *Server) coolKey(provider string, idx int, delay time.Duration) {
	s.keysMu.Lock()
	s.keyCooldown[keySlot(provider, idx)] = time.Now().Add(delay)
	s.keysMu.Unlock()
	s.markStateDirty()
}

func (s *Server) healthyKeyCount(provider string, total int) int {
	if total <= 1 {
		return total
	}
	now := time.Now()
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	n := 0
	for i := 0; i < total; i++ {
		if until, ok := s.keyCooldown[keySlot(provider, i)]; ok && now.Before(until) {
			continue
		}
		n++
	}
	return n
}

func (s *Server) keyPoolSnapshot(cfg *config.Config) map[string]keyPoolInfo {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	now := time.Now()
	out := make(map[string]keyPoolInfo, len(cfg.Providers))
	for name, prov := range cfg.Providers {
		if prov == nil {
			continue
		}
		keys := prov.EffectiveAPIKeys()
		if len(keys) == 0 {
			continue
		}
		cooling := 0
		for i := range keys {
			if until, ok := s.keyCooldown[keySlot(name, i)]; ok && now.Before(until) {
				cooling++
			}
		}
		out[name] = keyPoolInfo{Total: len(keys), Cooling: cooling}
	}
	return out
}

// noteProvider429 records a recent provider-level issue (429, 401/403, 5xx or
// pre-first-byte transport failure) for soft de-prioritization.
func (s *Server) noteProvider429(provider string) {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	s.provider429[provider] = s.now()
}

// deprioritizeRecent429 moves providers with a recent provider-level issue to
// the back without removing candidates, so allCooling short-circuits never
// false-trigger.
func (s *Server) deprioritizeRecent429(cands []candidate, keepFirst bool) []candidate {
	if s.getHealth() == nil {
		return cands
	}
	s.keysMu.Lock()
	now := s.now()
	recent := make(map[string]bool)
	for _, c := range cands {
		if t, ok := s.provider429[c.provider]; ok && now.Sub(t) < providerDeprioWindow {
			recent[c.provider] = true
		}
	}
	s.keysMu.Unlock()
	first := 0
	if keepFirst && len(cands) > 0 {
		first = 1
	}
	if first >= len(cands) {
		return cands
	}
	out := append([]candidate{}, cands[:first]...)
	var restGood, restRecent []candidate
	for _, c := range cands[first:] {
		if recent[c.provider] {
			restRecent = append(restRecent, c)
		} else {
			restGood = append(restGood, c)
		}
	}
	return append(append(out, restGood...), restRecent...)
}
