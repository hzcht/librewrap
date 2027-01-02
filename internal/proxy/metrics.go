package proxy

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/hzcht/librewrap/internal/budget"
)

// handleMetrics exposes Prometheus text metrics derived from the same snapshot
// as /stats. It never includes keys, request bodies or prompt content.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.observabilityAllowed(w, r, "metrics") {
		return
	}
	st := s.currentState()
	aliases, providers, _, unexpected, badTool, quotaExhausted, uptime, streamBreaks := s.stats.snapshot()
	extras := s.stats.snapshotExtras()
	cooldowns := s.getHealth().snapshot()
	providerCooldowns := s.getHealth().providerCooldownSnapshot()
	keys := s.keyPoolSnapshot(st.cfg)
	usage := s.providerUsageSnapshot(st.cfg)
	currency := st.cfg.BudgetGuard.Currency

	var p promWriter
	p.header("librewrap_build_info", "Build version information.", "gauge")
	p.sample("librewrap_build_info", labelSet("version", Version), 1)
	p.header("librewrap_uptime_seconds", "Process uptime in seconds.", "gauge")
	p.sample("librewrap_uptime_seconds", "", float64(uptime))

	p.header("librewrap_unexpected_cost_count_total", "Requests reporting usage.cost on a zero-cost pool model.", "counter")
	p.sample("librewrap_unexpected_cost_count_total", "", float64(unexpected.Count))
	p.header("librewrap_unexpected_cost_total", "Total unexpected cost value reported on zero-cost pool models.", "counter")
	p.sample("librewrap_unexpected_cost_total", labelSet("currency", currency), unexpected.TotalValue)
	p.header("librewrap_bad_tool_json_total", "Bad tool-call JSON validations.", "counter")
	p.sample("librewrap_bad_tool_json_total", "", float64(badTool))
	p.header("librewrap_bad_tool_delta_total", "Streamed tool-call deltas missing id or function name on first appearance.", "counter")
	p.sample("librewrap_bad_tool_delta_total", "", float64(extras.BadToolDeltaTotal))
	p.header("librewrap_quota_exhausted_total", "Provider quota exhaustion events.", "counter")
	p.sample("librewrap_quota_exhausted_total", "", float64(quotaExhausted))
	p.header("librewrap_stream_breaks_total", "Streams that ended with an error after the first byte, by cause.", "counter")
	seenCauses := map[string]bool{}
	for _, cause := range streamBreakCauseNames {
		seenCauses[cause] = true
		p.sample("librewrap_stream_breaks_total", labelSet("cause", cause), float64(extras.StreamBreakCauses[cause]))
	}
	for _, cause := range sortedMapKeys(extras.StreamBreakCauses) {
		if !seenCauses[cause] {
			p.sample("librewrap_stream_breaks_total", labelSet("cause", cause), float64(extras.StreamBreakCauses[cause]))
		}
	}
	p.header("librewrap_stream_breaks_real_total", "Streams that ended with a non-client error after the first byte.", "counter")
	p.sample("librewrap_stream_breaks_real_total", "", float64(streamBreaks))
	p.header("librewrap_cached_prompt_tokens_total", "Prompt tokens reported as cache hits by upstream usage.", "counter")
	p.sample("librewrap_cached_prompt_tokens_total", "", float64(extras.CachedPromptTokensTotal))
	var promptTotal, cachedTotal int64
	for _, c := range providers {
		promptTotal += c.PromptTokens
		cachedTotal += c.CachedPromptTokens
	}
	freshTotal := promptTotal - cachedTotal
	if freshTotal < 0 {
		freshTotal = 0
	}
	p.header("librewrap_fresh_prompt_tokens_total", "Prompt tokens not reported as cache hits (prompt_tokens minus cached_prompt_tokens).", "counter")
	p.sample("librewrap_fresh_prompt_tokens_total", "", float64(freshTotal))
	p.header("librewrap_policy_blocked_total", "Requests denied by local policy (budget caps), not upstream failures.", "counter")
	p.sample("librewrap_policy_blocked_total", "", float64(extras.PolicyBlockedTotal))
	p.header("librewrap_cancelled_cost_total", "Reported upstream cost of successful requests cancelled by the client.", "counter")
	p.sample("librewrap_cancelled_cost_total", labelSet("currency", currency), extras.CancelledCostTotal)
	p.header("librewrap_sticky_source_total", "Sticky session key resolutions by source.", "counter")
	for _, source := range sortedMapKeys(extras.StickySources) {
		p.sample("librewrap_sticky_source_total", labelSet("source", source), float64(extras.StickySources[source]))
	}
	p.header("librewrap_config_reloads_total", "Config reload outcomes.", "counter")
	for _, result := range []string{"ok", "rejected", "skipped"} {
		p.sample("librewrap_config_reloads_total", labelSet("result", result), float64(extras.Reloads[result]))
	}
	_, topShare := providerTop1(providers)
	p.header("librewrap_provider_top1_share", "Share of successful provider requests handled by the busiest provider.", "gauge")
	p.sample("librewrap_provider_top1_share", "", topShare)
	p.header("librewrap_provider_client_cancels_total", "Client-initiated stream cancellations per provider.", "counter")
	for _, name := range sortedMapKeys(providers) {
		p.sample("librewrap_provider_client_cancels_total", labelSet("provider", name), float64(providers[name].ClientCancels))
	}
	p.header("librewrap_provider_client_cancel_ratio", "Client cancellations divided by successful provider requests.", "gauge")
	for _, name := range sortedMapKeys(providers) {
		c := providers[name]
		ratio := 0.0
		if c.Requests > 0 {
			ratio = float64(c.ClientCancels) / float64(c.Requests)
		}
		p.sample("librewrap_provider_client_cancel_ratio", labelSet("provider", name), ratio)
	}

	writeCounterMetrics(&p, "librewrap_alias", "alias", aliases, currency)
	writeCounterMetrics(&p, "librewrap_provider", "provider", providers, currency)

	p.header("librewrap_provider_keys_total", "Configured API keys per provider.", "gauge")
	for _, name := range sortedMapKeys(keys) {
		p.sample("librewrap_provider_keys_total", labelSet("provider", name), float64(keys[name].Total))
	}
	p.header("librewrap_provider_keys_cooling", "API keys currently cooling per provider.", "gauge")
	for _, name := range sortedMapKeys(keys) {
		p.sample("librewrap_provider_keys_cooling", labelSet("provider", name), float64(keys[name].Cooling))
	}

	p.header("librewrap_cooldown_active", "Active provider/model cooldown.", "gauge")
	p.header("librewrap_cooldown_retry_after_seconds", "Remaining provider/model cooldown in seconds.", "gauge")
	for _, cd := range cooldowns {
		if !cd.Cooling {
			continue
		}
		p.sample("librewrap_cooldown_active", labelSet("provider", cd.Provider, "model", cd.Model, "reason", cd.Reason), 1)
		p.sample("librewrap_cooldown_retry_after_seconds", labelSet("provider", cd.Provider, "model", cd.Model), float64(cd.RetryAfterSec))
	}
	p.header("librewrap_provider_cooldown_active", "Active provider-wide cooldown.", "gauge")
	p.header("librewrap_provider_cooldown_retry_after_seconds", "Remaining provider-wide cooldown in seconds.", "gauge")
	for _, name := range sortedMapKeys(providerCooldowns) {
		cd := providerCooldowns[name]
		p.sample("librewrap_provider_cooldown_active", labelSet("provider", name, "reason", cd.Reason), 1)
		p.sample("librewrap_provider_cooldown_retry_after_seconds", labelSet("provider", name), float64(cd.RetryAfterSec))
	}

	p.header("librewrap_provider_quota_requests_per_minute", "Provider proactive requests in the current minute.", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_requests_per_minute", labelSet("provider", name), float64(usage[name].RequestsPerMinute))
	}
	p.header("librewrap_provider_quota_max_requests_per_minute", "Configured provider minute request cap (0 means unset).", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_max_requests_per_minute", labelSet("provider", name), float64(usage[name].MaxRequestsPerMinute))
	}
	p.header("librewrap_provider_quota_requests_per_day", "Provider proactive requests today.", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_requests_per_day", labelSet("provider", name), float64(usage[name].RequestsPerDay))
	}
	p.header("librewrap_provider_quota_max_requests_per_day", "Configured provider daily request cap (0 means unset).", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_max_requests_per_day", labelSet("provider", name), float64(usage[name].MaxRequestsPerDay))
	}
	p.header("librewrap_provider_quota_minute_resets_in_seconds", "Seconds until the provider minute quota window resets.", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_minute_resets_in_seconds", labelSet("provider", name), float64(usage[name].MinuteResetsInSec))
	}
	p.header("librewrap_provider_quota_day_resets_in_seconds", "Seconds until the provider daily quota window resets.", "gauge")
	for _, name := range sortedMapKeys(usage) {
		p.sample("librewrap_provider_quota_day_resets_in_seconds", labelSet("provider", name), float64(usage[name].DayResetsInSec))
	}

	writeBudgetMetrics(&p, s.guard.Status(), s.guard.NamedStatuses(), st.cfg.BudgetGuard.WarnRatio())

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, p.b.String())
}

func writeCounterMetrics(p *promWriter, prefix, labelName string, m map[string]counters, currency string) {
	if len(m) == 0 {
		return
	}
	names := sortedMapKeys(m)
	families := []struct {
		suffix string
		help   string
		value  func(counters) float64
		cost   bool
	}{
		{"_requests_total", "Completed requests.", func(c counters) float64 { return float64(c.Requests) }, false},
		{"_errors_total", "Failed requests.", func(c counters) float64 { return float64(c.Errors) }, false},
		{"_attempts_total", "Upstream attempts.", func(c counters) float64 { return float64(c.Attempts) }, false},
		{"_prompt_tokens_total", "Prompt tokens.", func(c counters) float64 { return float64(c.PromptTokens) }, false},
		{"_completion_tokens_total", "Completion tokens.", func(c counters) float64 { return float64(c.CompletionTokens) }, false},
		{"_cached_prompt_tokens_total", "Prompt tokens reported as cache hits.", func(c counters) float64 { return float64(c.CachedPromptTokens) }, false},
		{"_fresh_prompt_tokens_total", "Prompt tokens not reported as cache hits.", func(c counters) float64 {
			fresh := c.PromptTokens - c.CachedPromptTokens
			if fresh < 0 {
				fresh = 0
			}
			return float64(fresh)
		}, false},
		{"_policy_blocked_total", "Requests denied by local budget policy.", func(c counters) float64 { return float64(c.PolicyBlocked) }, false},
		{"_cancelled_cost_total", "Reported upstream cost of requests cancelled by the client.", func(c counters) float64 { return c.CancelledCost }, true},
		{"_cost_total", "Reported upstream cost in ledger currency.", func(c counters) float64 { return c.Cost }, true},
		{"_rate_limits_total", "429 rate-limit responses.", func(c counters) float64 { return float64(c.RateLimits) }, false},
		{"_ttft_seconds_sum", "Sum of time-to-first-token in seconds.", func(c counters) float64 { return float64(c.TTFTSumMS) / 1000 }, false},
		{"_ttft_seconds_count", "Count of requests with time-to-first-token.", func(c counters) float64 { return float64(c.TTFTCount) }, false},
		{"_bad_tool_json_total", "Bad tool-call JSON validations.", func(c counters) float64 { return float64(c.BadToolJSON) }, false},
		{"_bad_tool_delta_total", "Streamed tool-call deltas missing id or name.", func(c counters) float64 { return float64(c.BadToolDelta) }, false},
		{"_unexpected_cost_total", "Unexpected cost reports on zero-cost pool models.", func(c counters) float64 { return float64(c.UnexpectedCost) }, false},
		{"_quota_exhausted_total", "Provider quota exhaustion events.", func(c counters) float64 { return float64(c.QuotaExhausted) }, false},
		{"_stream_breaks_total", "Streams that ended with a non-client error after the first byte.", func(c counters) float64 { return float64(c.StreamBreaks) }, false},
		{"_client_cancels_total", "Client-initiated stream cancellations.", func(c counters) float64 { return float64(c.ClientCancels) }, false},
	}
	for _, family := range families {
		name := prefix + family.suffix
		p.header(name, family.help, "counter")
		for _, key := range names {
			labels := labelSet(labelName, key)
			if family.cost {
				labels = labelSet(labelName, key, "currency", currency)
			}
			p.sample(name, labels, family.value(m[key]))
		}
	}
}

func writeBudgetMetrics(p *promWriter, global budget.Status, named map[string]budget.Status, warnAt float64) {
	usedRatio, _, limited := budgetStatusUsage(global)
	warning := 0.0
	if limited && warnAt > 0 && usedRatio >= warnAt {
		warning = 1
	}
	p.header("librewrap_budget_used_ratio", "Tightest global budget used fraction (spend+reserved over caps).", "gauge")
	p.sample("librewrap_budget_used_ratio", labelSet("currency", global.Currency), usedRatio)
	p.header("librewrap_budget_warning", "Global budget at or above warn_at (1 = warning, 0 = ok).", "gauge")
	p.sample("librewrap_budget_warning", labelSet("currency", global.Currency), warning)
	p.header("librewrap_budget_spent_today", "Budget spend today in ledger currency.", "gauge")
	p.sample("librewrap_budget_spent_today", labelSet("currency", global.Currency), global.SpentToday)
	p.header("librewrap_budget_spent_month", "Budget spend this month in ledger currency.", "gauge")
	p.sample("librewrap_budget_spent_month", labelSet("currency", global.Currency), global.SpentMonth)
	p.header("librewrap_budget_reserved", "Budget amount currently reserved in ledger currency.", "gauge")
	p.sample("librewrap_budget_reserved", labelSet("currency", global.Currency), global.Reserved)
	p.header("librewrap_budget_daily_limit", "Global daily budget limit (0 means unlimited).", "gauge")
	p.sample("librewrap_budget_daily_limit", labelSet("currency", global.Currency), global.DailyLimit)
	p.header("librewrap_budget_monthly_limit", "Global monthly budget limit (0 means unlimited).", "gauge")
	p.sample("librewrap_budget_monthly_limit", labelSet("currency", global.Currency), global.MonthlyLimit)

	p.header("librewrap_named_budget_used_ratio", "Tightest named budget used fraction (spend+reserved over caps).", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		ratio, _, ok := budgetStatusUsage(st)
		if !ok {
			ratio = 0
		}
		p.sample("librewrap_named_budget_used_ratio", labelSet("budget", name, "currency", st.Currency), ratio)
	}
	p.header("librewrap_named_budget_warning", "Named budget at or above warn_at (1 = warning, 0 = ok).", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		ratio, _, limited := budgetStatusUsage(st)
		warn := 0.0
		if limited && warnAt > 0 && ratio >= warnAt {
			warn = 1
		}
		p.sample("librewrap_named_budget_warning", labelSet("budget", name, "currency", st.Currency), warn)
	}
	p.header("librewrap_named_budget_spent_today", "Named budget spend today in ledger currency.", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		p.sample("librewrap_named_budget_spent_today", labelSet("budget", name, "currency", st.Currency), st.SpentToday)
	}
	p.header("librewrap_named_budget_spent_month", "Named budget spend this month in ledger currency.", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		p.sample("librewrap_named_budget_spent_month", labelSet("budget", name, "currency", st.Currency), st.SpentMonth)
	}
	p.header("librewrap_named_budget_reserved", "Named budget amount currently reserved in ledger currency.", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		p.sample("librewrap_named_budget_reserved", labelSet("budget", name, "currency", st.Currency), st.Reserved)
	}
	p.header("librewrap_named_budget_daily_limit", "Named daily budget limit (0 means unlimited).", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		p.sample("librewrap_named_budget_daily_limit", labelSet("budget", name, "currency", st.Currency), st.DailyLimit)
	}
	p.header("librewrap_named_budget_monthly_limit", "Named monthly budget limit (0 means unlimited).", "gauge")
	for _, name := range sortedMapKeys(named) {
		st := named[name]
		p.sample("librewrap_named_budget_monthly_limit", labelSet("budget", name, "currency", st.Currency), st.MonthlyLimit)
	}
}

type promWriter struct {
	b strings.Builder
}

func (p *promWriter) header(name, help, typ string) {
	fmt.Fprintf(&p.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func (p *promWriter) sample(name, labels string, value float64) {
	if labels == "" {
		fmt.Fprintf(&p.b, "%s %g\n", name, value)
		return
	}
	fmt.Fprintf(&p.b, "%s{%s} %g\n", name, labels, value)
}

func labelSet(kv ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[i])
		b.WriteString(`="`)
		b.WriteString(promEscape(kv[i+1]))
		b.WriteByte('"')
	}
	return b.String()
}

func promEscape(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return strings.ReplaceAll(v, `"`, `\"`)
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
