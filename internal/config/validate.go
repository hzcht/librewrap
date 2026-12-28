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
	if c.PoolHealth.BaseCooldownSec <= 0 {
		add("pool_health.base_cooldown_sec must be positive")
	}
	if c.PoolHealth.MaxCooldownSec < c.PoolHealth.BaseCooldownSec {
		add("pool_health.max_cooldown_sec must be >= base_cooldown_sec")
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
	if len(p.EffectiveAPIKeys()) == 0 {
		add("provider %q: api_key or api_keys must contain an environment reference", name)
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
		if math.IsNaN(m.CostPer1MInput) || math.IsNaN(m.CostPer1MOutput) || m.CostPer1MInput < 0 || m.CostPer1MOutput < 0 {
			add("provider %q model %q: prices must be non-negative", name, mname)
		}
		if m.ContextWindow < 0 || m.MaxOutputTokens < 0 {
			add("provider %q model %q: context_window and max_output_tokens must be non-negative", name, mname)
		}
	}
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
	case "round_robin", "priority", "balanced":
	default:
		add("alias %q: strategy must be \"round_robin\", \"priority\" or \"balanced\" (got %q)", name, a.Strategy)
	}
	switch a.Type {
	case "pool":
		c.validatePoolAlias(name, a, add)
	case "direct":
		c.validateDirectAlias(name, a, add)
	default:
		add("alias %q: type must be \"pool\" or \"direct\" (got %q)", name, a.Type)
	}
	if a.Sticky.Enabled && (a.Sticky.TTLSec <= 0 || a.Sticky.Header == "") {
		add("alias %q: sticky requires header and positive ttl_sec", name)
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
		if m.Paid() {
			add("alias %q: pool entry %s is paid; pools must be zero-cost (use a direct alias with budget_guard_enforced)", name, key)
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
	} else if m.Paid() && !a.BudgetGuardEnforced {
		add("alias %q: paid model %q/%q requires budget_guard_enforced: true", name, a.Provider, a.Model)
	}
	if a.FallbackPolicy.EnabledFor(a.Type) {
		add("alias %q: direct alias cannot enable fallback", name)
	}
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
