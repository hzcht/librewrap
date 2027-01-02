package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Validate checks cross-references, prices, limits and security invariants.
// It returns one error listing every finding, or nil for a valid config.
func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}
	c.validateBasics(add)
	c.validateProviders(add)
	c.validateAliases(add)
	c.validateBudgetPolicies(add)
	if len(errs) > 0 {
		return errors.New("invalid config:\n - " + strings.Join(errs, "\n - "))
	}
	return nil
}

func (c *Config) validateBasics(add func(string, ...any)) {
	if c.Version != "1" {
		add("version: unsupported %q (want \"1\")", c.Version)
	}
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		add("server.listen: must be host:port (%v)", err)
	} else if err := validateListenPort(c.Server.Listen); err != nil {
		add("server.listen: %v", err)
	}
	if c.Server.ReadTimeoutSec <= 0 || c.Server.FirstTokenTimeoutSec <= 0 || c.Server.IdleTimeoutSec <= 0 || c.Server.FailoverDeadlineSec <= 0 || c.Server.StreamIdleTimeoutSec <= 0 {
		add("server timeouts must be positive")
	}
	switch c.Logging.Level {
	case "debug", "info", "warn", "error":
	default:
		add("logging.level: invalid %q", c.Logging.Level)
	}
	switch c.Logging.Format {
	case "json", "console":
	default:
		add("logging.format: invalid %q", c.Logging.Format)
	}
	bg := c.BudgetGuard
	if bg.Currency == "" {
		add("budget_guard.currency must not be empty")
	}
	if math.IsNaN(bg.Limits.Daily) || math.IsNaN(bg.Limits.Monthly) || bg.Limits.Daily < 0 || bg.Limits.Monthly < 0 {
		add("budget_guard.limits must be non-negative numbers")
	}
	if bg.OnLimitExceeded.HTTPStatus < 400 || bg.OnLimitExceeded.HTTPStatus > 599 {
		add("budget_guard.on_limit_exceeded.http_status: invalid %d", bg.OnLimitExceeded.HTTPStatus)
	}
	if bg.AssumedMaxOutputTokens <= 0 {
		add("budget_guard.assumed_max_output_tokens must be positive")
	}
	if bg.DayBoundary != "local" && bg.DayBoundary != "utc" {
		add("budget_guard.day_boundary must be \"local\" or \"utc\" (got %q)", bg.DayBoundary)
	}
	if bg.WarnAt != nil && (math.IsNaN(*bg.WarnAt) || *bg.WarnAt < 0 || *bg.WarnAt > 1) {
		add("budget_guard.warn_at must be between 0 and 1 (0 disables warnings)")
	}
	for name, b := range bg.Budgets {
		if b == nil {
			add("budget_guard.budgets[%q]: empty definition", name)
			continue
		}
		if strings.TrimSpace(name) == "" {
			add("budget_guard.budgets: name must not be empty")
		}
		if math.IsNaN(b.DailyLimit) || math.IsNaN(b.MonthlyLimit) || b.DailyLimit < 0 || b.MonthlyLimit < 0 {
			add("budget_guard.budgets[%q]: limits must be non-negative numbers", name)
		}
		if b.DayBoundary != "" && b.DayBoundary != "local" && b.DayBoundary != "utc" {
			add("budget_guard.budgets[%q]: day_boundary must be \"local\" or \"utc\" (got %q)", name, b.DayBoundary)
		}
		switch b.OnCapMode() {
		case BudgetOnCapBlock, BudgetOnCapDowngrade, BudgetOnCapWarn:
		default:
			add("budget_guard.budgets[%q]: on_cap must be \"block\", \"downgrade\" or \"warn\" (got %q)", name, b.OnCap)
		}
		if b.OnCapMode() == BudgetOnCapDowngrade {
			if strings.TrimSpace(b.DowngradeTo) == "" {
				add("budget_guard.budgets[%q]: on_cap: downgrade requires downgrade_to", name)
			}
			if !b.HardStopEnabled() {
				add("budget_guard.budgets[%q]: on_cap: downgrade requires hard_stop: true", name)
			}
		} else if b.DowngradeTo != "" {
			add("budget_guard.budgets[%q]: downgrade_to is only valid with on_cap: downgrade", name)
		}
	}
	if c.PoolHealth.BaseCooldownSec <= 0 {
		add("pool_health.base_cooldown_sec must be positive")
	}
	if c.PoolHealth.MaxCooldownSec < c.PoolHealth.BaseCooldownSec {
		add("pool_health.max_cooldown_sec must be >= base_cooldown_sec")
	}
	if c.PoolHealth.RateLimitCooldownSec < 0 || c.PoolHealth.ServerErrorCooldownSec < 0 || c.PoolHealth.NetworkCooldownSec < 0 {
		add("pool_health class cooldowns must be non-negative")
	}
	if c.PoolHealth.Jitter != nil && (math.IsNaN(*c.PoolHealth.Jitter) || *c.PoolHealth.Jitter < 0 || *c.PoolHealth.Jitter > 1) {
		add("pool_health.jitter must be between 0 and 1 (0 disables jitter)")
	}
	if err := checkProxyRoute(c.Proxy.URL); err != nil {
		add("proxy.url: %v", err)
	}
}

// checkProxyRoute accepts "", "direct" or an http(s)/socks5 proxy URL.
func checkProxyRoute(raw string) error {
	if raw == "" || raw == "direct" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return errors.New("must be \"direct\" or an absolute http(s)/socks5 URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return fmt.Errorf("unsupported scheme %q (want http, https, socks5 or socks5h)", u.Scheme)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("must not contain a path, query or fragment")
	}
	return nil
}

func validateListenPort(listen string) error {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port must be 1..65535 (got %q)", port)
	}
	return nil
}

func (c *Config) validateProviders(add func(string, ...any)) {
	if len(c.Providers) == 0 {
		add("providers must not be empty")
	}
	for name, p := range c.Providers {
		if p == nil {
			add("provider %q: empty definition", name)
			continue
		}
		c.validateProvider(name, p, add)
	}
}

func (c *Config) validateProvider(name string, p *Provider, add func(string, ...any)) {
	bg := c.BudgetGuard
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		add("provider %q: base_url must be an absolute http(s) URL", name)
	}
	if p.Currency != bg.Currency {
		add("provider %q: currency %q must match budget_guard.currency %q (no FX conversion in MVP)", name, p.Currency, bg.Currency)
	}
	if p.TimeoutSec <= 0 {
		add("provider %q: timeout_sec must be positive", name)
	}
	if p.MaxInFlight < 0 {
		add("provider %q: max_in_flight must be non-negative", name)
	}
	if p.MaxRequestsPerMinute < 0 {
		add("provider %q: max_requests_per_minute must be non-negative", name)
	}
	if p.MaxRequestsPerDay < 0 {
		add("provider %q: max_requests_per_day must be non-negative", name)
	}
	if p.Runtime != "" {
		switch p.Runtime {
		case "ollama", "lmstudio", "llamacpp":
			if !isLoopbackBaseURL(p.BaseURL) {
				add("provider %q: local runtime %q requires a loopback base_url", name, p.Runtime)
			}
		default:
			add("provider %q: runtime must be \"ollama\", \"lmstudio\" or \"llamacpp\" (got %q)", name, p.Runtime)
		}
	}
	if p.Keyless && len(p.EffectiveAPIKeys()) > 0 {
		add("provider %q: keyless must not be combined with api_key/api_keys", name)
	}
	if len(p.EffectiveAPIKeys()) == 0 && !isLoopbackBaseURL(p.BaseURL) && !p.Keyless {
		add("provider %q: api_key or api_keys must reference ${ENV_VAR} or keyring:service/account (or set keyless: true for an explicit keyless endpoint; loopback local providers may omit it)", name)
	}
	if err := checkProxyRoute(p.ProxyURL); err != nil {
		add("provider %q: proxy_url: %v", name, err)
	}
	if p.ModelsURL != "" {
		mu, merr := url.Parse(p.ModelsURL)
		if merr != nil || mu.Host == "" || (mu.Scheme != "http" && mu.Scheme != "https") {
			add("provider %q: models_url must be an absolute http(s) URL", name)
		}
	}
	if len(p.Models) == 0 {
		add("provider %q: models must not be empty", name)
	}
	for mname, m := range p.Models {
		if m == nil {
			add("provider %q model %q: empty definition", name, mname)
			continue
		}
		if strings.TrimSpace(m.UpstreamName) == "" {
			add("provider %q model %q: upstream_name must not be empty", name, mname)
		}
		if math.IsNaN(m.CostPer1MInput) || math.IsNaN(m.CostPer1MOutput) || math.IsNaN(m.CostPer1MCachedInput) ||
			m.CostPer1MInput < 0 || m.CostPer1MOutput < 0 || m.CostPer1MCachedInput < 0 {
			add("provider %q model %q: prices must be non-negative", name, mname)
		}
		if m.ContextWindow < 0 || m.MaxOutputTokens < 0 {
			add("provider %q model %q: context_window and max_output_tokens must be non-negative", name, mname)
		}
		if m.StreamIdleTimeoutSec < 0 {
			add("provider %q model %q: stream_idle_timeout_sec must be non-negative", name, mname)
		}
		for from, to := range m.ParamDialect {
			if from != "max_tokens" || to != "max_completion_tokens" {
				add("provider %q model %q: param_dialect only supports max_tokens -> max_completion_tokens (got %q -> %q)", name, mname, from, to)
			}
		}
	}
}

func isLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Config) validateAliases(add func(string, ...any)) {
	if len(c.Aliases) == 0 {
		add("aliases must not be empty")
	}
	for name, a := range c.Aliases {
		if a == nil {
			add("alias %q: empty definition", name)
			continue
		}
		c.validateAlias(name, a, add)
	}
}

func (c *Config) validateAlias(name string, a *Alias, add func(string, ...any)) {
	switch a.Strategy {
	case "round_robin", "priority", "balanced", "latency", "cost", "p2c", "headroom", "reset-aware":
	default:
		add("alias %q: strategy must be \"round_robin\", \"priority\", \"balanced\", \"latency\", \"cost\", \"p2c\", \"headroom\" or \"reset-aware\" (got %q)", name, a.Strategy)
	}
	if a.Budget != "" {
		if _, ok := c.BudgetGuard.Budgets[a.Budget]; !ok {
			add("alias %q: references unknown budget_guard.budgets[%q]", name, a.Budget)
		}
	}
	if a.ReserveMaxOutputTokens < 0 || a.EscalationMinReserveSec < 0 {
		add("alias %q: reserve_max_output_tokens and escalation_min_reserve_sec must be non-negative", name)
	}
	if a.MaxTTFTSec < 0 {
		add("alias %q: max_ttft_sec must be non-negative", name)
	}
	switch a.Type {
	case "pool":
		c.validatePoolAlias(name, a, add)
	case "direct":
		c.validateDirectAlias(name, a, add)
	case "ladder":
		c.validateLadderAlias(name, a, add)
	default:
		add("alias %q: type must be \"pool\", \"direct\" or \"ladder\" (got %q)", name, a.Type)
	}
	if a.Sticky.Enabled && (a.Sticky.TTLSec <= 0 || a.Sticky.Header == "") {
		add("alias %q: sticky requires header and positive ttl_sec", name)
	}
	switch a.Sticky.Mode {
	case "", "pin", "rendezvous":
	default:
		add("alias %q: sticky.mode must be \"pin\" or \"rendezvous\" (got %q)", name, a.Sticky.Mode)
	}
	if a.ContextWindow < 0 || a.MaxOutputTokens < 0 {
		add("alias %q: context_window and max_output_tokens must be non-negative", name)
	}
	if a.FallbackPolicy.FallbackUntilFirstByte != nil && !*a.FallbackPolicy.FallbackUntilFirstByte {
		add("alias %q: fallback_until_first_byte_only cannot be false", name)
	}
	if a.FallbackPolicy.MaxRetries != nil && *a.FallbackPolicy.MaxRetries < 0 {
		add("alias %q: fallback_policy.max_retries must be non-negative", name)
	}
	for _, st := range a.FallbackPolicy.RetryOnStatus {
		if st < 100 || st > 599 {
			add("alias %q: invalid retry status %d", name, st)
		}
	}
}

func (c *Config) validatePoolAlias(name string, a *Alias, add func(string, ...any)) {
	if a.Provider != "" || a.Model != "" {
		add("alias %q: pool must use pool entries, not provider/model", name)
	}
	if len(a.Pool) == 0 {
		add("alias %q: pool must not be empty", name)
	}
	seen := map[string]bool{}
	for i, e := range a.Pool {
		if e.MaxTTFTSec < 0 {
			add("alias %q: pool[%d] max_ttft_sec must be non-negative", name, i)
		}
		key := e.Provider + "/" + e.Model
		if seen[key] {
			add("alias %q: duplicate pool entry %s", name, key)
		}
		seen[key] = true
		p := c.Providers[e.Provider]
		if p == nil {
			add("alias %q: pool[%d] references unknown provider %q", name, i, e.Provider)
			continue
		}
		m := p.Models[e.Model]
		if m == nil {
			add("alias %q: pool[%d] references unknown model %q/%q", name, i, e.Provider, e.Model)
			continue
		}
		if m.Paid() && a.Budget == "" {
			add("alias %q: pool entry %s is paid; zero-cost pools are required unless the alias binds a named budget_guard.budgets entry", name, key)
		}
	}
	sort.SliceStable(a.Pool, func(i, j int) bool { return a.Pool[i].Priority < a.Pool[j].Priority })
}

func (c *Config) validateDirectAlias(name string, a *Alias, add func(string, ...any)) {
	p := c.Providers[a.Provider]
	if p == nil {
		add("alias %q: references unknown provider %q", name, a.Provider)
	} else if m := p.Models[a.Model]; m == nil {
		add("alias %q: references unknown model %q/%q", name, a.Provider, a.Model)
	} else if m.Paid() && !a.BudgetGuardEnforced && a.Budget == "" {
		add("alias %q: paid model %q/%q requires budget_guard_enforced: true or a named budget binding", name, a.Provider, a.Model)
	}
	if a.FallbackPolicy.EnabledFor(a.Type) {
		add("alias %q: direct alias cannot enable fallback", name)
	}
}

func (c *Config) validateLadderAlias(name string, a *Alias, add func(string, ...any)) {
	if a.Provider != "" || a.Model != "" || len(a.Pool) > 0 {
		add("alias %q: ladder must not define provider/model/pool", name)
	}
	if len(a.Tiers) < 2 {
		add("alias %q: ladder requires at least two tiers", name)
	}
	seen := map[string]bool{}
	for i, tier := range a.Tiers {
		if seen[tier] {
			add("alias %q: duplicate tier %q", name, tier)
		}
		seen[tier] = true
		ta := c.Aliases[tier]
		if ta == nil {
			add("alias %q: tier[%d] references unknown alias %q", name, i, tier)
			continue
		}
		if ta.Type != "pool" && ta.Type != "direct" {
			add("alias %q: tier %q must be a pool or direct alias", name, tier)
		}
		if ta.ExplicitOnly {
			add("alias %q: tier %q is explicit_only and cannot participate in a ladder", name, tier)
		}
		if ta.Type == "pool" && len(ta.Pool) > 0 {
			hasPaid := false
			for _, e := range ta.Pool {
				if p := c.Providers[e.Provider]; p != nil {
					if m := p.Models[e.Model]; m != nil && m.Paid() {
						hasPaid = true
						break
					}
				}
			}
			if hasPaid && ta.Budget == "" && !ta.BudgetGuardEnforced {
				add("alias %q: paid tier %q must bind a named budget or enable budget_guard_enforced", name, tier)
			}
		}
		if i == len(a.Tiers)-1 && ta.Budget != "" {
			if b := c.BudgetGuard.Budgets[ta.Budget]; b != nil && !b.HardStopEnabled() && b.OnCapMode() != BudgetOnCapWarn {
				add("alias %q: last tier budget %q must have hard_stop: true (or on_cap: warn)", name, ta.Budget)
			}
		}
	}
	allowed := map[string]bool{"pool_exhausted": true, "candidates_exhausted": true, "capability_gap": true, "context_gap": true, "client_error": true, "budget_exhausted": true}
	for _, r := range a.EscalateOn {
		if !allowed[r] || r == "client_error" || r == "budget_exhausted" {
			add("alias %q: escalate_on contains unsupported reason %q (allowed: pool_exhausted, candidates_exhausted, capability_gap, context_gap)", name, r)
		}
	}
}

// validateBudgetPolicies checks named-budget overflow targets: downgrade_to must
// exist, must not be explicit_only, must not be more expensive than the source
// alias, and must not form a downgrade cycle.
func (c *Config) validateBudgetPolicies(add func(string, ...any)) {
	for name, a := range c.Aliases {
		if a == nil || a.Budget == "" {
			continue
		}
		b := c.BudgetGuard.Budgets[a.Budget]
		if b == nil || b.OnCapMode() != BudgetOnCapDowngrade {
			continue
		}
		targetName := b.DowngradeTo
		if targetName == "" {
			continue // reported by validateBasics
		}
		target := c.Aliases[targetName]
		if target == nil {
			add("alias %q: budget %q downgrade_to references unknown alias %q", name, a.Budget, targetName)
			continue
		}
		if targetName == name {
			add("alias %q: budget %q downgrade_to must not point to the same alias", name, a.Budget)
			continue
		}
		if target.ExplicitOnly {
			add("alias %q: budget %q downgrade_to %q must not be explicit_only", name, a.Budget, targetName)
		}
		srcIn, srcOut := c.aliasMaxPrices(a, map[string]bool{name: true})
		dstIn, dstOut := c.aliasMaxPrices(target, map[string]bool{targetName: true})
		if dstIn > srcIn || dstOut > srcOut {
			add("alias %q: budget %q downgrade_to %q must not be more expensive than the source alias", name, a.Budget, targetName)
		}
	}
	for name := range c.Aliases {
		seen := map[string]bool{}
		cur := name
		for cur != "" {
			if seen[cur] {
				if cur == name {
					add("alias %q: budget downgrade_to cycle detected", name)
				}
				break
			}
			seen[cur] = true
			a := c.Aliases[cur]
			if a == nil || a.Budget == "" {
				break
			}
			b := c.BudgetGuard.Budgets[a.Budget]
			if b == nil || b.OnCapMode() != BudgetOnCapDowngrade {
				break
			}
			cur = b.DowngradeTo
		}
	}
}

// aliasMaxPrices returns the highest configured input/output prices across an
// alias. It is used only to validate that a downgrade target is not upward.
func (c *Config) aliasMaxPrices(a *Alias, seen map[string]bool) (input, output float64) {
	if a == nil {
		return 0, 0
	}
	switch a.Type {
	case "direct":
		if p := c.Providers[a.Provider]; p != nil {
			if m := p.Models[a.Model]; m != nil {
				return m.CostPer1MInput, m.CostPer1MOutput
			}
		}
	case "ladder":
		for _, tier := range a.Tiers {
			if seen[tier] {
				continue
			}
			seen[tier] = true
			in, out := c.aliasMaxPrices(c.Aliases[tier], seen)
			if in > input {
				input = in
			}
			if out > output {
				output = out
			}
		}
	default:
		for _, e := range a.Pool {
			p := c.Providers[e.Provider]
			if p == nil {
				continue
			}
			m := p.Models[e.Model]
			if m == nil {
				continue
			}
			if m.CostPer1MInput > input {
				input = m.CostPer1MInput
			}
			if m.CostPer1MOutput > output {
				output = m.CostPer1MOutput
			}
		}
	}
	return input, output
}

// AliasNames returns configured alias names in lexicographic order.
func (c *Config) AliasNames() []string {
	names := make([]string, 0, len(c.Aliases))
	for name := range c.Aliases {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
