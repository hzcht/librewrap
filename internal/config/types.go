package config

import "github.com/hzcht/librewrap/internal/budget"

// Config is the root YAML document accepted by Load and Parse.
type Config struct {
	Version       string               `yaml:"version"`
	Server        ServerConfig         `yaml:"server"`
	Proxy         ProxyConfig          `yaml:"proxy"`
	Logging       LoggingConfig        `yaml:"logging"`
	BudgetGuard   BudgetGuardConfig    `yaml:"budget_guard"`
	UsageFallback UsageFallbackConfig  `yaml:"usage_fallback"`
	PoolHealth    PoolHealthConfig     `yaml:"pool_health"`
	Providers     map[string]*Provider `yaml:"providers"`
	Aliases       map[string]*Alias    `yaml:"aliases"`
}

// ProxyConfig sets the explicit upstream route. URL is a proxy URL
// (http, https, socks5, socks5h), "direct" for no proxy, or empty to use
// HTTP_PROXY/HTTPS_PROXY/NO_PROXY from the environment.
type ProxyConfig struct {
	URL string `yaml:"url"`
}

// ProxyFor returns the effective proxy route for a provider: its proxy_url
// override when set, otherwise the global proxy.url.
func (c *Config) ProxyFor(p *Provider) string {
	if p != nil && p.ProxyURL != "" {
		return p.ProxyURL
	}
	return c.Proxy.URL
}

// PoolHealthConfig controls passive cooldown of rate-limited or failing pool
// candidates. Disabled leaves every candidate eligible on every request.
type PoolHealthConfig struct {
	Enabled                *bool    `yaml:"enabled"`
	BaseCooldownSec        int      `yaml:"base_cooldown_sec"`
	MaxCooldownSec         int      `yaml:"max_cooldown_sec"`
	RateLimitCooldownSec   int      `yaml:"rate_limit_cooldown_sec"`
	ServerErrorCooldownSec int      `yaml:"server_error_cooldown_sec"`
	NetworkCooldownSec     int      `yaml:"network_cooldown_sec"`
	Jitter                 *float64 `yaml:"jitter"`
	EjectOnPaidUsage       *bool    `yaml:"eject_on_paid_usage"`
}

// DefaultPoolHealthJitter is the default cooldown jitter fraction (0 disables).
const DefaultPoolHealthJitter = 0.2

// JitterFraction returns the configured cooldown jitter fraction (0..1).
func (p PoolHealthConfig) JitterFraction() float64 {
	if p.Jitter == nil {
		return DefaultPoolHealthJitter
	}
	return *p.Jitter
}

// IsEnabled reports whether pool candidate cooldown is active; it defaults on.
func (p PoolHealthConfig) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

// ShouldEjectOnPaidUsage reports whether a zero-cost pool candidate reporting
// a positive usage.cost should be cooled down; it defaults on.
func (p PoolHealthConfig) ShouldEjectOnPaidUsage() bool {
	return p.EjectOnPaidUsage == nil || *p.EjectOnPaidUsage
}

// ServerConfig controls the listener, client auth key and timeouts.
type ServerConfig struct {
	Listen               string `yaml:"listen"`
	APIKey               string `yaml:"api_key"`
	ReadTimeoutSec       int    `yaml:"read_timeout_sec"`
	FirstTokenTimeoutSec int    `yaml:"first_token_timeout_sec"`
	IdleTimeoutSec       int    `yaml:"idle_timeout_sec"`
	FailoverDeadlineSec  int    `yaml:"failover_deadline_sec"`
	StreamIdleTimeoutSec int    `yaml:"stream_idle_timeout_sec"`
	PIDFile              string `yaml:"pid_file"`
	StateFile            string `yaml:"state_file"`
	WatchConfig          bool   `yaml:"watch_config"`
}

// LoggingConfig controls structured request logs; bodies and keys are never logged.
type LoggingConfig struct {
	Level          string `yaml:"level"`
	Format         string `yaml:"format"`
	LogTokensCount bool   `yaml:"log_tokens_count"`
	LogSpending    bool   `yaml:"log_spending"`
	EventsFile     string `yaml:"events_file"` // optional JSONL event log path
}

// BudgetGuardConfig controls pre-request reservation, caps and ledger storage.
type BudgetGuardConfig struct {
	Currency               string                        `yaml:"currency"`
	DayBoundary            string                        `yaml:"day_boundary"`
	Limits                 BudgetLimits                  `yaml:"limits"`
	Budgets                map[string]*NamedBudgetConfig `yaml:"budgets"`
	StoragePath            string                        `yaml:"storage_path"`
	OnLimitExceeded        LimitExceededConfig           `yaml:"on_limit_exceeded"`
	AssumedMaxOutputTokens int                           `yaml:"assumed_max_output_tokens"`
	WarnAt                 *float64                      `yaml:"warn_at"`
}

// DefaultBudgetWarnAt is the spend fraction that triggers budget soft warnings.
const DefaultBudgetWarnAt = 0.8

// WarnRatio returns the configured warning fraction (0 disables warnings).
func (bg BudgetGuardConfig) WarnRatio() float64 {
	if bg.WarnAt == nil {
		return DefaultBudgetWarnAt
	}
	return *bg.WarnAt
}

// NamedBudgetConfig is one independently capped budget referenced by aliases.
type NamedBudgetConfig struct {
	DailyLimit   float64 `yaml:"daily_limit"`
	MonthlyLimit float64 `yaml:"monthly_limit"`
	HardStop     *bool   `yaml:"hard_stop"`
	DayBoundary  string  `yaml:"day_boundary"`
	OnCap        string  `yaml:"on_cap"`
	DowngradeTo  string  `yaml:"downgrade_to"`
}

// Named budget overflow modes.
const (
	BudgetOnCapBlock     = "block"
	BudgetOnCapDowngrade = "downgrade"
	BudgetOnCapWarn      = "warn"
)

// OnCapMode returns the configured overflow mode; block is the fail-closed default.
func (b NamedBudgetConfig) OnCapMode() string {
	if b.OnCap == "" {
		return BudgetOnCapBlock
	}
	return b.OnCap
}

// HardStopEnabled reports whether the budget refuses requests at its cap; it defaults on.
func (b NamedBudgetConfig) HardStopEnabled() bool {
	return b.HardStop == nil || *b.HardStop
}

// BudgetConfigs converts named budgets into Budget Guard options.
func (bg BudgetGuardConfig) BudgetConfigs() map[string]budget.BudgetConfig {
	out := make(map[string]budget.BudgetConfig, len(bg.Budgets))
	for name, b := range bg.Budgets {
		if b == nil {
			continue
		}
		boundary := b.DayBoundary
		if boundary == "" {
			boundary = bg.DayBoundary
		}
		out[name] = budget.BudgetConfig{
			DailyLimit:   b.DailyLimit,
			MonthlyLimit: b.MonthlyLimit,
			DayBoundary:  boundary,
			HardStop:     b.HardStopEnabled(),
		}
	}
	return out
}

// BudgetLimits holds caps; zero disables the corresponding limit.
type BudgetLimits struct {
	Daily   float64 `yaml:"daily"`
	Monthly float64 `yaml:"monthly"`
}

// LimitExceededConfig shapes the HTTP response when Budget Guard denies a request.
type LimitExceededConfig struct {
	HTTPStatus int    `yaml:"http_status"`
	ErrorType  string `yaml:"error_type"`
	Message    string `yaml:"message"`
}

// UsageFallbackConfig toggles heuristic token estimation and stream usage injection.
type UsageFallbackConfig struct {
	Enabled              *bool  `yaml:"enabled"`
	Tokenizer            string `yaml:"tokenizer"`
	IncludeUsageInStream *bool  `yaml:"include_usage_in_stream"`
}

// EstimateEnabled reports whether heuristic token estimates should be used.
func (u UsageFallbackConfig) EstimateEnabled() bool {
	return u.Enabled == nil || *u.Enabled
}

// InjectStreamUsage reports whether stream_options.include_usage should be forced on.
func (u UsageFallbackConfig) InjectStreamUsage() bool {
	return u.IncludeUsageInStream == nil || *u.IncludeUsageInStream
}

// Provider is one OpenAI-compatible upstream with its model price table.
type Provider struct {
	BaseURL              string            `yaml:"base_url"`
	APIKey               string            `yaml:"api_key"`
	APIKeys              []string          `yaml:"api_keys"`
	Keyless              bool              `yaml:"keyless"` // explicit opt-in for public endpoints that issue no key
	Currency             string            `yaml:"currency"`
	TimeoutSec           int               `yaml:"timeout_sec"`
	MaxInFlight          int               `yaml:"max_in_flight"`
	MaxRequestsPerMinute int               `yaml:"max_requests_per_minute"` // proactive per-provider guard (0 = unlimited)
	MaxRequestsPerDay    int               `yaml:"max_requests_per_day"`    // proactive per-provider guard (0 = unlimited)
	TrustUsageCost       bool              `yaml:"trust_usage_cost"`
	ProxyURL             string            `yaml:"proxy_url"`
	ModelsURL            string            `yaml:"models_url"` // optional doctor/probe catalog override
	Runtime              string            `yaml:"runtime"`    // optional local runtime: ollama|lmstudio|llamacpp
	Models               map[string]*Model `yaml:"models"`
}

// EffectiveAPIKeys returns the deduplicated non-empty key list. APIKey is first.
// Callers must never log or expose the returned values.
func (p *Provider) EffectiveAPIKeys() []string {
	seen := make(map[string]struct{}, len(p.APIKeys)+1)
	var out []string
	for _, key := range append([]string{p.APIKey}, p.APIKeys...) {
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// Model maps a local model name to an upstream id, its prices and capabilities.
type Model struct {
	UpstreamName          string            `yaml:"upstream_name"`
	CostPer1MInput        float64           `yaml:"cost_per_1m_input"`
	CostPer1MOutput       float64           `yaml:"cost_per_1m_output"`
	CostPer1MCachedInput  float64           `yaml:"cost_per_1m_cached_input"`
	ContextWindow         int               `yaml:"context_window"`
	MaxOutputTokens       int               `yaml:"max_output_tokens"`
	SupportsTools         *bool             `yaml:"supports_tools"`
	SupportsStreamOptions *bool             `yaml:"supports_stream_options"`
	StreamIdleTimeoutSec  int               `yaml:"stream_idle_timeout_sec"`
	ParamDialect          map[string]string `yaml:"param_dialect"`
}

// StreamOptionsSupported reports whether stream_options.include_usage may be injected; defaults on.
func (m *Model) StreamOptionsSupported() bool {
	return m.SupportsStreamOptions == nil || *m.SupportsStreamOptions
}

// Paid reports whether either token price is non-zero.
func (m *Model) Paid() bool {
	return m.CostPer1MInput > 0 || m.CostPer1MOutput > 0
}

// ToolsSupported reports whether the model accepts tools; it defaults to true.
func (m *Model) ToolsSupported() bool {
	return m.SupportsTools == nil || *m.SupportsTools
}

// Alias is a client-facing model name resolved to a direct route or a pool.
type Alias struct {
	Type                    string         `yaml:"type"`
	Strategy                string         `yaml:"strategy"`
	Provider                string         `yaml:"provider"`
	Model                   string         `yaml:"model"`
	BudgetGuardEnforced     bool           `yaml:"budget_guard_enforced"`
	Budget                  string         `yaml:"budget"`
	ExplicitOnly            bool           `yaml:"explicit_only"`
	ReserveMaxOutputTokens  int            `yaml:"reserve_max_output_tokens"`
	MaxTTFTSec              int            `yaml:"max_ttft_sec"`
	ContextWindow           int            `yaml:"context_window"`
	MaxOutputTokens         int            `yaml:"max_output_tokens"`
	Sticky                  StickyConfig   `yaml:"sticky"`
	Pool                    []PoolEntry    `yaml:"pool"`
	Tiers                   []string       `yaml:"tiers"`
	EscalateOn              []string       `yaml:"escalate_on"`
	EscalationMinReserveSec int            `yaml:"escalation_min_reserve_sec"`
	RestickAfterEscalation  bool           `yaml:"restick_after_escalation"`
	FallbackPolicy          FallbackPolicy `yaml:"fallback_policy"`
}

// PoolEntry is one provider/model candidate in a pool, ordered by priority.
type PoolEntry struct {
	Provider   string `yaml:"provider"`
	Model      string `yaml:"model"`
	Priority   int    `yaml:"priority"`
	MaxTTFTSec int    `yaml:"max_ttft_sec"`
}

// StickyConfig controls per-conversation model pinning.
type StickyConfig struct {
	Enabled              bool   `yaml:"enabled"`
	Header               string `yaml:"header"`
	FallbackToClientHash bool   `yaml:"fallback_to_client_hash"`
	TTLSec               int    `yaml:"ttl_sec"`
	Mode                 string `yaml:"mode"` // pin (default) | rendezvous
}

// FallbackPolicy controls pre-first-chunk retries across pool candidates.
type FallbackPolicy struct {
	Enabled                *bool `yaml:"enabled"`
	RetryOnStatus          []int `yaml:"retry_on_status"`
	MaxRetries             *int  `yaml:"max_retries"`
	FallbackUntilFirstByte *bool `yaml:"fallback_until_first_byte_only"`
}

// EnabledFor reports whether fallback applies; pools default to on, direct aliases to off.
func (p FallbackPolicy) EnabledFor(aliasType string) bool {
	if p.Enabled != nil {
		return *p.Enabled
	}
	return aliasType == "pool"
}
