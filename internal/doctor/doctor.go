// Package doctor runs read-only diagnostics for librewrap.
//
// REQ-DOCTOR-001: no chat completion calls are made; only GET /models per
// provider (using models_url when set), GET /healthz (and /stats when
// unauthenticated) on the local gateway, config/ledger/opencode.jsonc reads.
// Secret values are never printed or returned; env checks report only variable
// names and presence.
// REQ-DOCTOR-002: warnings cover models missing context_window/max_output_tokens,
// max_retries caps, assumed_max_output_tokens below a paid model limit,
// opencode.jsonc providers.librewrap baseURL/alias/limit mismatches, legacy
// budget_guard_enforced aliases without named budgets, billing_blocked provider
// cooldowns, unavailable OS keyring backends for keyring: references, and stale
// binary/config state; a binary built by `go run` is skipped for mtime checks.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/envfile"
	"github.com/hzcht/librewrap/internal/jsonc"
	"github.com/hzcht/librewrap/internal/keyring"
	"github.com/hzcht/librewrap/internal/netx"
)

const (
	providerCheckTimeout = 6 * time.Second
	localCheckTimeout    = 2 * time.Second
	maxModelsBody        = 4 << 10
	maxConcurrentChecks  = 8
)

var (
	envRefPattern     = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	keyringRefPattern = regexp.MustCompile(`keyring:[A-Za-z0-9._/-]+`)
)

// Options configures a doctor run.
type Options struct {
	ConfigPath   string
	EnvPath      string
	OpencodePath string // path to opencode.jsonc; default ~/.config/opencode/opencode.jsonc
	BinaryPath   string // server binary path for staleness check; empty skips go run temp builds
}

// EnvRef reports presence (never values) of an environment variable referenced
// by the config.
type EnvRef struct {
	Name      string `json:"name"`
	InEnv     bool   `json:"in_env"`
	InEnvFile bool   `json:"in_env_file"`
}

// ProviderCheck is the result of GET {base_url}/models for one provider.
type ProviderCheck struct {
	Provider   string `json:"provider"`
	Route      string `json:"route"`
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
	Note       string `json:"note,omitempty"`
}

// ServerCheck describes the local gateway /healthz probe.
type ServerCheck struct {
	URL            string   `json:"url"`
	Reachable      bool     `json:"reachable"`
	HTTPStatus     int      `json:"http_status,omitempty"`
	Service        string   `json:"service,omitempty"`
	Version        string   `json:"version,omitempty"`
	StartedAt      string   `json:"started_at,omitempty"`
	ConfigLoadedAt string   `json:"config_loaded_at,omitempty"`
	BillingBlocked []string `json:"billing_blocked,omitempty"`
	ColdReserves   []string `json:"cold_reserves,omitempty"`
	Note           string   `json:"note,omitempty"`
}

// Report is the complete doctor output.
type Report struct {
	OK          bool            `json:"ok"`
	DurationMS  int64           `json:"duration_ms"`
	ConfigPath  string          `json:"config_path"`
	ConfigOK    bool            `json:"config_ok"`
	ConfigError string          `json:"config_error,omitempty"`
	EnvRefs     []EnvRef        `json:"env_refs"`
	Providers   []ProviderCheck `json:"providers"`
	Server      ServerCheck     `json:"server"`
	Budget      *budget.Status  `json:"budget,omitempty"`
	Warnings    []string        `json:"warnings"`
}

// Run performs diagnostics. It always returns a populated Report; config load
// failures are reported in the report rather than returned as an error.
func Run(ctx context.Context, opts Options) Report {
	start := time.Now()
	rep := Report{
		ConfigPath: opts.ConfigPath,
		EnvRefs:    []EnvRef{},
		Providers:  []ProviderCheck{},
		Warnings:   []string{},
	}
	envMap := map[string]string{}
	if opts.EnvPath != "" {
		m, err := envfile.ReadMap(opts.EnvPath)
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("env file unreadable: %v", err))
		} else {
			envMap = m
		}
	}
	lookup := func(name string) (string, bool) {
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v, true
		}
		v, ok := envMap[name]
		return v, ok
	}
	raw, readErr := os.ReadFile(opts.ConfigPath)
	if readErr == nil {
		rep.EnvRefs = collectEnvRefs(raw, envMap)
		for _, ref := range rep.EnvRefs {
			if !ref.InEnv && !ref.InEnvFile {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("env variable %s is not set in environment or env file", ref.Name))
			}
		}
		if refs := collectKeyringRefs(raw); len(refs) > 0 {
			if err := keyring.Available(); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf(
					"OS keyring unavailable for %d reference(s) (%s): %v", len(refs), strings.Join(refs, ", "), err))
			}
		}
	}
	cfg, err := config.LoadWithLookup(opts.ConfigPath, lookup)
	if err != nil {
		rep.ConfigError = err.Error()
		rep.Warnings = append(rep.Warnings, "config load failed; provider, server and budget checks skipped")
		rep.DurationMS = time.Since(start).Milliseconds()
		return rep
	}
	rep.ConfigOK = true
	rep.Providers = checkProviders(ctx, cfg)
	rep.Server = checkServer(ctx, cfg)
	for _, blocked := range rep.Server.BillingBlocked {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("provider %s: key OK, chat blocked: billing_blocked; top up the account or check billing", blocked))
	}
	for _, reserve := range rep.Server.ColdReserves {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("cold_reserve: %s has 0 requests since server start", reserve))
	}
	rep.Budget = checkBudget(cfg, &rep)
	rep.Warnings = append(rep.Warnings, configWarnings(cfg)...)
	rep.Warnings = append(rep.Warnings, localTierWarnings(cfg)...)
	if ocPath := resolveOpencodePath(opts.OpencodePath); ocPath != "" {
		rep.Warnings = append(rep.Warnings, checkOpencode(cfg, ocPath)...)
	}
	checkStaleness(&rep, opts.ConfigPath, opts.BinaryPath)
	rep.OK = rep.ConfigOK && rep.Server.Reachable
	for _, p := range rep.Providers {
		if !p.OK {
			rep.OK = false
		}
	}
	rep.DurationMS = time.Since(start).Milliseconds()
	return rep
}

func collectEnvRefs(raw []byte, envMap map[string]string) []EnvRef {
	seen := map[string]bool{}
	names := make([]string, 0)
	for _, m := range envRefPattern.FindAllSubmatch(raw, -1) {
		name := string(m[1])
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	slices.Sort(names)
	refs := make([]EnvRef, 0, len(names))
	for _, name := range names {
		v, ok := os.LookupEnv(name)
		_, inFile := envMap[name]
		refs = append(refs, EnvRef{Name: name, InEnv: ok && v != "", InEnvFile: inFile})
	}
	return refs
}

func collectKeyringRefs(raw []byte) []string {
	seen := map[string]bool{}
	refs := make([]string, 0)
	for _, ref := range keyringRefPattern.FindAllString(string(raw), -1) {
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	slices.Sort(refs)
	return refs
}

func checkProviders(ctx context.Context, cfg *config.Config) []ProviderCheck {
	names := make([]string, 0, len(cfg.Providers))
	for name, p := range cfg.Providers {
		if p != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	out := make([]ProviderCheck, len(names))
	sem := make(chan struct{}, maxConcurrentChecks)
	var wg sync.WaitGroup
	for i, name := range names {
		prov := cfg.Providers[name]
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, pname string, p *config.Provider) {
			defer wg.Done()
			defer func() { <-sem }()
			out[idx] = checkProvider(ctx, cfg, pname, p)
		}(i, name, prov)
	}
	wg.Wait()
	return out
}

func checkProvider(ctx context.Context, cfg *config.Config, name string, prov *config.Provider) ProviderCheck {
	timeout := providerCheckTimeout
	if prov.TimeoutSec > 0 && time.Duration(prov.TimeoutSec)*time.Second < timeout {
		timeout = time.Duration(prov.TimeoutSec) * time.Second
	}
	check := ProviderCheck{Provider: name, Route: RouteLabel(cfg, prov)}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Transport: netx.Transport(cfg.ProxyFor(prov), timeout)}
	url := prov.ModelsURL
	if url == "" {
		url = strings.TrimRight(prov.BaseURL, "/") + "/models"
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, url, nil)
	if err != nil {
		check.Note = fmt.Sprintf("build request: %v", err)
		return check
	}
	key := prov.APIKey
	if keys := prov.EffectiveAPIKeys(); len(keys) > 0 {
		key = keys[0]
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")
	start := time.Now()
	resp, err := client.Do(req)
	check.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		check.Note = err.Error()
		return check
	}
	defer func() {
		// NOERR: body close errors are not actionable in a read-only check.
		_ = resp.Body.Close()
	}()
	// NOERR: we only care about reachability and do not parse the catalog.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxModelsBody))
	check.HTTPStatus = resp.StatusCode
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		check.OK = true
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		check.Note = "authentication failed"
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		check.Note = "models endpoint unsupported"
	default:
		check.Note = fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(http.StatusText(resp.StatusCode)))
	}
	return check
}

// RouteLabel reports the effective proxy route as direct/proxy/env without
// exposing the proxy URL or credentials.
func RouteLabel(cfg *config.Config, prov *config.Provider) string {
	route := cfg.ProxyFor(prov)
	switch route {
	case "":
		return "env"
	case "direct":
		return "direct"
	default:
		return "proxy"
	}
}

func localDialAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func checkServer(ctx context.Context, cfg *config.Config) ServerCheck {
	base := "http://" + localDialAddr(cfg.Server.Listen)
	check := ServerCheck{URL: base + "/healthz"}
	client := &http.Client{Timeout: localCheckTimeout}
	callCtx, cancel := context.WithTimeout(ctx, localCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, check.URL, nil)
	if err != nil {
		check.Note = err.Error()
		return check
	}
	resp, err := client.Do(req)
	if err != nil {
		check.Note = err.Error()
		return check
	}
	defer func() {
		// NOERR: body close errors are not actionable for a health check.
		_ = resp.Body.Close()
	}()
	check.HTTPStatus = resp.StatusCode
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxModelsBody))
	if resp.StatusCode != http.StatusOK {
		check.Note = fmt.Sprintf("healthz returned HTTP %d", resp.StatusCode)
		return check
	}
	var h struct {
		Status     string `json:"status"`
		Service    string `json:"service"`
		Version    string `json:"version"`
		StartedAt  string `json:"started_at"`
		ConfigLoad string `json:"config_loaded_at"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		check.Note = "healthz response is not JSON"
		return check
	}
	check.Service = h.Service
	check.Version = h.Version
	check.StartedAt = h.StartedAt
	if h.Service != "librewrap" {
		check.Note = "healthz did not report service=librewrap (stale build?)"
		return check
	}
	check.Reachable = true
	if cfg.Server.APIKey == "" {
		check.ConfigLoadedAt = fetchConfigLoadedAt(callCtx, client, base, cfg, &check)
	}
	return check
}

func fetchConfigLoadedAt(ctx context.Context, client *http.Client, base string, cfg *config.Config, check *ServerCheck) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/stats", nil)
	if err != nil {
		check.Note = "stats probe failed"
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		check.Note = "stats unavailable"
		return ""
	}
	defer func() {
		// NOERR: body close errors are not actionable for a stats probe.
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		check.Note = fmt.Sprintf("stats returned HTTP %d", resp.StatusCode)
		return ""
	}
	var st struct {
		ConfigLoadedAt    string `json:"config_loaded_at"`
		ProviderCooldowns map[string]struct {
			Reason     string `json:"reason"`
			LastStatus int    `json:"last_status"`
		} `json:"provider_cooldowns"`
		Providers map[string]struct {
			Requests int64 `json:"requests"`
			Errors   int64 `json:"errors"`
		} `json:"providers"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		check.Note = "stats response is not JSON"
		return ""
	}
	names := make([]string, 0)
	for name, cd := range st.ProviderCooldowns {
		if cd.Reason == "billing_blocked" {
			names = append(names, fmt.Sprintf("%s (HTTP %d)", name, cd.LastStatus))
		}
	}
	slices.Sort(names)
	check.BillingBlocked = names
	check.ColdReserves = coldReserves(cfg, st.Providers)
	return st.ConfigLoadedAt
}

func coldReserves(cfg *config.Config, providers map[string]struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
},
) []string {
	if cfg == nil || len(providers) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0)
	for aliasName, alias := range cfg.Aliases {
		if alias == nil || alias.Type != "pool" {
			continue
		}
		for _, e := range alias.Pool {
			stat, ok := providers[e.Provider]
			if !ok || stat.Requests+stat.Errors > 0 {
				continue
			}
			item := fmt.Sprintf("%s/%s in alias %s", e.Provider, e.Model, aliasName)
			if seen[item] {
				continue
			}
			seen[item] = true
			out = append(out, item)
		}
	}
	slices.Sort(out)
	return out
}

func localTierWarnings(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	local := map[string]bool{}
	var names []string
	for name, p := range cfg.Providers {
		if p == nil || p.Runtime == "" {
			continue
		}
		local[name] = true
		names = append(names, fmt.Sprintf("%s (%s)", name, p.Runtime))
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	used := false
	for _, a := range cfg.Aliases {
		if a == nil {
			continue
		}
		if a.Type == "direct" && local[a.Provider] {
			used = true
		}
		for _, e := range a.Pool {
			if local[e.Provider] {
				used = true
			}
		}
	}
	if used {
		return []string{fmt.Sprintf("local tier available: %s; local floor can absorb ideation/summarization at 0 cost; run librewrap drill --tier local",
			strings.Join(names, ", "))}
	}
	return []string{fmt.Sprintf("local tier configured but not referenced by any alias: %s; add a librewrap/local alias or drill --tier local",
		strings.Join(names, ", "))}
}

func checkBudget(cfg *config.Config, rep *Report) *budget.Status {
	guard, err := budget.New(budget.Options{
		DayBoundary:  cfg.BudgetGuard.DayBoundary,
		Budgets:      cfg.BudgetGuard.BudgetConfigs(),
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("budget ledger check failed: %v", err))
		return nil
	}
	st := guard.Status()
	if warnAt := cfg.BudgetGuard.WarnRatio(); warnAt > 0 {
		appendBudgetWarning(&rep.Warnings, "global", st, warnAt)
		named := guard.NamedStatuses()
		names := make([]string, 0, len(named))
		for name := range named {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			appendBudgetWarning(&rep.Warnings, name, named[name], warnAt)
		}
	}
	return &st
}

func appendBudgetWarning(warnings *[]string, name string, st budget.Status, warnAt float64) {
	ratio, remaining := -1.0, 0.0
	limited := false
	check := func(limit, spent float64) {
		if limit <= 0 {
			return
		}
		used := spent + st.Reserved
		r := used / limit
		if !limited || r > ratio {
			ratio = r
		}
		rem := limit - used
		if !limited || rem < remaining {
			remaining = rem
		}
		limited = true
	}
	check(st.DailyLimit, st.SpentToday)
	check(st.MonthlyLimit, st.SpentMonth)
	if !limited || ratio < warnAt {
		return
	}
	if remaining < 0 {
		remaining = 0
	}
	*warnings = append(*warnings, fmt.Sprintf("budget warning: %s at %.1f%% of cap (%.2f %s remaining; warn_at=%.2f)",
		name, ratio*100, remaining, st.Currency, warnAt))
}

func resolveOpencodePath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	for _, name := range []string{"opencode.jsonc", "opencode.json"} {
		p := filepath.Join(home, ".config", "opencode", name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

type opencodeDoc struct {
	Model     string `json:"model"`
	Providers map[string]struct {
		Settings struct {
			BaseURL string `json:"baseURL"`
		} `json:"settings"`
		Models map[string]struct {
			ModelID string `json:"modelID"`
			Limit   struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
		} `json:"models"`
	} `json:"providers"`
}

func stripJSONC(data []byte) []byte {
	return jsonc.Strip(data)
}

func opencodeAliasLimits(cfg *config.Config, alias *config.Alias) (int, int) {
	if alias == nil {
		return 0, 0
	}
	ctxLen, maxOut := alias.ContextWindow, alias.MaxOutputTokens
	if alias.Type == "direct" {
		if prov := cfg.Providers[alias.Provider]; prov != nil {
			if mdl := prov.Models[alias.Model]; mdl != nil {
				if ctxLen == 0 {
					ctxLen = mdl.ContextWindow
				}
				if maxOut == 0 {
					maxOut = mdl.MaxOutputTokens
				}
			}
		}
		return ctxLen, maxOut
	}
	minCtx, minOut := 0, 0
	for _, entry := range alias.Pool {
		prov := cfg.Providers[entry.Provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[entry.Model]
		if mdl == nil {
			continue
		}
		if mdl.ContextWindow > 0 && (minCtx == 0 || mdl.ContextWindow < minCtx) {
			minCtx = mdl.ContextWindow
		}
		if mdl.MaxOutputTokens > 0 && (minOut == 0 || mdl.MaxOutputTokens < minOut) {
			minOut = mdl.MaxOutputTokens
		}
	}
	if ctxLen == 0 {
		ctxLen = minCtx
	}
	if maxOut == 0 {
		maxOut = minOut
	}
	return ctxLen, maxOut
}

// checkOpencode compares providers.librewrap in opencode.jsonc with the loaded
// config: base URL, known aliases and reported context/output limits.
func checkOpencode(cfg *config.Config, path string) []string {
	data, err := os.ReadFile(path) // #nosec G304 -- opencode config path is operator-selected.
	if err != nil {
		return []string{fmt.Sprintf("opencode config unreadable: %v", err)}
	}
	var doc opencodeDoc
	if err := json.Unmarshal(stripJSONC(data), &doc); err != nil {
		return []string{fmt.Sprintf("opencode config invalid JSON: %v", err)}
	}
	prov, ok := doc.Providers["librewrap"]
	if !ok {
		return []string{"opencode_missing_provider: opencode config has no providers.librewrap entry"}
	}
	warnings := []string{}
	expectedURL := "http://" + localDialAddr(cfg.Server.Listen) + "/v1"
	if prov.Settings.BaseURL != "" && prov.Settings.BaseURL != expectedURL {
		warnings = append(warnings, fmt.Sprintf("opencode_base_url_mismatch: providers.librewrap.settings.baseURL=%s, expected %s", prov.Settings.BaseURL, expectedURL))
	}
	keys := make([]string, 0, len(prov.Models))
	knownIDs := map[string]bool{}
	for key, m := range prov.Models {
		id := m.ModelID
		if id == "" {
			id = key
		}
		knownIDs[id] = true
	}
	if doc.Model != "" && !knownIDs[doc.Model] {
		warnings = append(warnings, fmt.Sprintf("opencode_default_model_bypass: default model %q is not served by providers.librewrap; traffic bypasses librewrap and Budget Guard", doc.Model))
	}
	for key := range prov.Models {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		m := prov.Models[key]
		modelID := m.ModelID
		if modelID == "" {
			modelID = key
		}
		alias, ok := cfg.Aliases[modelID]
		if !ok {
			warnings = append(warnings, fmt.Sprintf("opencode_unknown_model: providers.librewrap.models.%s -> %s is not configured", key, modelID))
			continue
		}
		expCtx, expOut := opencodeAliasLimits(cfg, alias)
		if m.Limit.Context > 0 && expCtx > 0 && m.Limit.Context != expCtx {
			warnings = append(warnings, fmt.Sprintf("opencode_context_mismatch: %s limit.context=%d, librewrap reports %d", modelID, m.Limit.Context, expCtx))
		}
		if m.Limit.Output > 0 && expOut > 0 && m.Limit.Output != expOut {
			warnings = append(warnings, fmt.Sprintf("opencode_output_mismatch: %s limit.output=%d, librewrap reports %d", modelID, m.Limit.Output, expOut))
		}
	}
	return warnings
}

func configWarnings(cfg *config.Config) []string {
	warnings := []string{}
	missingCtx := []string{}
	missingOut := []string{}
	for provName, prov := range cfg.Providers {
		if prov == nil {
			continue
		}
		for modelName, mdl := range prov.Models {
			if mdl == nil {
				continue
			}
			id := provName + "/" + modelName
			if mdl.ContextWindow <= 0 {
				missingCtx = append(missingCtx, id)
			}
			if mdl.MaxOutputTokens <= 0 {
				missingOut = append(missingOut, id)
			}
		}
	}
	slices.Sort(missingCtx)
	slices.Sort(missingOut)
	if len(missingCtx) > 0 {
		warnings = append(warnings, "models without context_window (not filtered by size): "+strings.Join(missingCtx, ", "))
	}
	if len(missingOut) > 0 {
		warnings = append(warnings, "models without max_output_tokens: "+strings.Join(missingOut, ", "))
	}
	for _, name := range cfg.AliasNames() {
		alias := cfg.Aliases[name]
		if alias.Type != "pool" || alias.FallbackPolicy.MaxRetries == nil {
			continue
		}
		attempts := *alias.FallbackPolicy.MaxRetries + 1
		if attempts < len(alias.Pool) {
			warnings = append(warnings, fmt.Sprintf("alias %s: max_retries=%d caps attempts at %d of %d pool candidates",
				name, *alias.FallbackPolicy.MaxRetries, attempts, len(alias.Pool)))
		}
	}
	assumed := cfg.BudgetGuard.AssumedMaxOutputTokens
	seen := map[string]bool{}
	for _, name := range cfg.AliasNames() {
		alias := cfg.Aliases[name]
		if alias.Type != "direct" || !alias.BudgetGuardEnforced {
			continue
		}
		prov := cfg.Providers[alias.Provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[alias.Model]
		if mdl == nil || mdl.MaxOutputTokens <= assumed {
			continue
		}
		key := alias.Provider + "/" + alias.Model
		if seen[key] {
			continue
		}
		seen[key] = true
		warnings = append(warnings, fmt.Sprintf("assumed_max_output_tokens=%d is below %s/%s max_output_tokens=%d; budget reservation may under-estimate unless clients send max_tokens",
			assumed, alias.Provider, alias.Model, mdl.MaxOutputTokens))
	}
	for _, name := range cfg.AliasNames() {
		alias := cfg.Aliases[name]
		if alias == nil || !alias.BudgetGuardEnforced || alias.Budget != "" {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("alias %s: legacy budget_guard_enforced without a named budget uses in-memory reservations only; run librewrap migrate-budgets", name))
	}
	return warnings
}

func checkStaleness(rep *Report, configPath, binaryPath string) {
	srv := rep.Server
	if !srv.Reachable || srv.StartedAt == "" {
		return
	}
	started, err := time.Parse(time.RFC3339, srv.StartedAt)
	if err != nil {
		rep.Warnings = append(rep.Warnings, "server started_at is not RFC3339")
		return
	}
	exe := binaryPath
	if exe == "" {
		if candidate, err := os.Executable(); err == nil && !isGoRunTempBinary(candidate) {
			exe = candidate
		}
	}
	if exe != "" {
		if info, err := os.Stat(exe); err == nil && info.ModTime().After(started.Add(time.Second)) {
			rep.Warnings = append(rep.Warnings, "server_stale_binary: running binary was modified after server start; consider `librewrap restart`")
		}
	}
	if abs, err := filepath.Abs(configPath); err == nil {
		if info, err := os.Stat(abs); err == nil && info.ModTime().After(started.Add(time.Second)) {
			loaded, lerr := time.Parse(time.RFC3339, srv.ConfigLoadedAt)
			if lerr != nil || info.ModTime().After(loaded.Add(time.Second)) {
				rep.Warnings = append(rep.Warnings, "config_changed_after_start: config file is newer than the loaded config; reload or restart")
			}
		}
	}
}

// isGoRunTempBinary reports whether exe is a temporary binary built by
// `go run`; its fresh mtime says nothing about the running server binary.
func isGoRunTempBinary(exe string) bool {
	lower := strings.ToLower(exe)
	if strings.Contains(lower, "go-build") {
		return true
	}
	temp := strings.ToLower(os.TempDir())
	return temp != "" && strings.HasPrefix(lower, temp)
}

// WriteJSON encodes the report as indented JSON.
func WriteJSON(w io.Writer, rep Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return fmt.Errorf("encode doctor report: %w", err)
	}
	return nil
}

// WriteText writes a human-readable report.
func WriteText(w io.Writer, rep Report) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	configVerdict := "FAILED"
	if rep.ConfigOK {
		configVerdict = "OK"
	}
	if _, err := fmt.Fprintf(tw, "config: %s\n", configVerdict); err != nil {
		return fmt.Errorf("write doctor report: %w", err)
	}
	if rep.ConfigError != "" {
		if _, err := fmt.Fprintf(tw, "config_error: %s\n", rep.ConfigError); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
	}
	for _, ref := range rep.EnvRefs {
		where := "missing"
		switch {
		case ref.InEnv && ref.InEnvFile:
			where = "env+file"
		case ref.InEnv:
			where = "env"
		case ref.InEnvFile:
			where = "file"
		}
		if _, err := fmt.Fprintf(tw, "env %s: %s\n", ref.Name, where); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
	}
	if len(rep.Providers) > 0 {
		if _, err := fmt.Fprintln(tw, "\nPROVIDER\tROUTE\tSTATUS\tHTTP\tLATENCY\tNOTE"); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
		for _, p := range rep.Providers {
			status := "error"
			if p.OK {
				status = "ok"
			}
			httpStatus := "-"
			if p.HTTPStatus > 0 {
				httpStatus = fmt.Sprintf("%d", p.HTTPStatus)
			}
			note := p.Note
			if note == "" {
				note = "-"
			}
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%dms\t%s\n", p.Provider, p.Route, status, httpStatus, p.LatencyMS, note); err != nil {
				return fmt.Errorf("write doctor report: %w", err)
			}
		}
	}
	if rep.ConfigOK {
		serverLine := "unreachable"
		if rep.Server.Reachable {
			serverLine = fmt.Sprintf("reachable version=%s started_at=%s config_loaded_at=%s", rep.Server.Version, rep.Server.StartedAt, rep.Server.ConfigLoadedAt)
		} else if rep.Server.Note != "" {
			serverLine = "unreachable (" + rep.Server.Note + ")"
		}
		if _, err := fmt.Fprintf(tw, "\nserver: %s\n", serverLine); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
	}
	if rep.Budget != nil {
		if _, err := fmt.Fprintf(tw, "budget: currency=%s spent_today=%.4f/%.2f spent_month=%.4f/%.2f reserved=%.4f\n",
			rep.Budget.Currency, rep.Budget.SpentToday, rep.Budget.DailyLimit,
			rep.Budget.SpentMonth, rep.Budget.MonthlyLimit, rep.Budget.Reserved); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
	}
	for _, warning := range rep.Warnings {
		if _, err := fmt.Fprintf(tw, "warning: %s\n", warning); err != nil {
			return fmt.Errorf("write doctor report: %w", err)
		}
	}
	verdict := "ok"
	if !rep.OK {
		verdict = "issues"
	}
	if _, err := fmt.Fprintf(tw, "\nsummary: %s (%dms)\n", verdict, rep.DurationMS); err != nil {
		return fmt.Errorf("write doctor report: %w", err)
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush doctor report: %w", err)
	}
	return nil
}
