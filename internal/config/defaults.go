package config

import "strings"

func (c *Config) applyDefaults() {
	if c.Version == "" {
		c.Version = "1"
	}
	c.applyServerDefaults()
	c.applyLoggingDefaults()
	c.applyBudgetDefaults()
	c.applyPoolHealthDefaults()
	c.applyProviderDefaults()
	c.applyAliasDefaults()
}

func (c *Config) applyServerDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = "127.0.0.1:8080"
	}
	if c.Server.ReadTimeoutSec <= 0 {
		c.Server.ReadTimeoutSec = 30
	}
	if c.Server.FirstTokenTimeoutSec <= 0 {
		c.Server.FirstTokenTimeoutSec = 15
	}
	if c.Server.IdleTimeoutSec <= 0 {
		c.Server.IdleTimeoutSec = 60
	}
	if c.Server.FailoverDeadlineSec <= 0 {
		c.Server.FailoverDeadlineSec = 45
	}
	if c.Server.StreamIdleTimeoutSec <= 0 {
		c.Server.StreamIdleTimeoutSec = 90
	}
	if c.Server.PIDFile == "" {
		c.Server.PIDFile = "./data/librewrap.pid"
	}
}

func (c *Config) applyLoggingDefaults() {
	if c.Logging.Level == "" {
		c.Logging.Level = "info"
	}
	if c.Logging.Format == "" {
		c.Logging.Format = "json"
	}
}

func (c *Config) applyBudgetDefaults() {
	bg := &c.BudgetGuard
	if bg.Currency == "" {
		bg.Currency = "RUB"
	}
	if bg.StoragePath == "" {
		bg.StoragePath = "./data/usage.json"
	}
	if bg.OnLimitExceeded.HTTPStatus == 0 {
		bg.OnLimitExceeded.HTTPStatus = 402
	}
	if bg.OnLimitExceeded.ErrorType == "" {
		bg.OnLimitExceeded.ErrorType = "budget_exceeded"
	}
	if bg.OnLimitExceeded.Message == "" {
		bg.OnLimitExceeded.Message = "Budget Guard: limit reached. Spending halted."
	}
	if bg.AssumedMaxOutputTokens <= 0 {
		bg.AssumedMaxOutputTokens = 4096
	}
	if bg.DayBoundary == "" {
		bg.DayBoundary = "local"
	}
	for name, b := range bg.Budgets {
		if b == nil {
			continue
		}
		_ = name
		if b.DayBoundary == "" {
			b.DayBoundary = bg.DayBoundary
		}
	}
	if c.UsageFallback.Tokenizer == "" {
		c.UsageFallback.Tokenizer = "chars_div_4"
	}
}

func (c *Config) applyPoolHealthDefaults() {
	if c.PoolHealth.BaseCooldownSec <= 0 {
		c.PoolHealth.BaseCooldownSec = 30
	}
	if c.PoolHealth.MaxCooldownSec <= 0 {
		c.PoolHealth.MaxCooldownSec = 300
	}
	if c.PoolHealth.RateLimitCooldownSec <= 0 {
		c.PoolHealth.RateLimitCooldownSec = 15
	}
	if c.PoolHealth.ServerErrorCooldownSec <= 0 {
		c.PoolHealth.ServerErrorCooldownSec = 60
	}
	if c.PoolHealth.NetworkCooldownSec <= 0 {
		c.PoolHealth.NetworkCooldownSec = 90
	}
}

func (c *Config) applyProviderDefaults() {
	for _, p := range c.Providers {
		if p == nil {
			continue
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.Currency == "" {
			p.Currency = c.BudgetGuard.Currency
		}
		if p.TimeoutSec <= 0 {
			p.TimeoutSec = 60
		}
		if p.APIKey == "" {
			if keys := p.EffectiveAPIKeys(); len(keys) > 0 {
				p.APIKey = keys[0]
			}
		}
	}
}

func (c *Config) applyAliasDefaults() {
	for _, a := range c.Aliases {
		if a == nil {
			continue
		}
		if a.Strategy == "" {
			if a.Type == "pool" {
				a.Strategy = "round_robin"
			} else {
				a.Strategy = "priority"
			}
		}
		if a.Sticky.Header == "" {
			a.Sticky.Header = "X-Session-ID"
		}
		if a.Sticky.TTLSec <= 0 {
			a.Sticky.TTLSec = 3600
		}
		if a.Sticky.Mode == "" {
			a.Sticky.Mode = "pin"
		}
		if len(a.FallbackPolicy.RetryOnStatus) == 0 {
			a.FallbackPolicy.RetryOnStatus = []int{404, 429, 500, 502, 503, 504}
		}
		if a.Type == "ladder" && len(a.EscalateOn) == 0 {
			a.EscalateOn = []string{"pool_exhausted", "candidates_exhausted", "capability_gap", "context_gap"}
		}
	}
}
