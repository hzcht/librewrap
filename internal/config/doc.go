// Package config loads, defaults and validates librewrap YAML configuration.
//
// REQ-CONF-001: strict YAML (unknown fields rejected) with ${ENV} references
// for every secret (api_key and every api_keys element); literal keys are
// rejected at load time. LoadWithLookup/ParseWithLookup accept an injectable
// lookup for fresh-.env hot reload and diagnostics.
// REQ-CONF-002: zero-cost pools reject paid models unless the alias binds a
// named budget_guard.budgets entry; paid direct aliases require budget_guard_enforced
// or a named budget and fallback disabled. Ladders need >=2 pool/direct tiers,
// reject explicit_only tiers, require hard_stop on the last tier's budget, and
// only accept escalation reasons pool_exhausted/candidates_exhausted/capability_gap/
// context_gap. budget_guard.warn_at (0..1, default 0.8, 0 disables) controls soft
// budget warnings without changing admission.
// REQ-CONF-003: provider currencies must equal budget_guard.currency (no FX).
// REQ-CONF-004: pool_health defaults to enabled with base/max cooldowns and
// validates that max_cooldown_sec >= base_cooldown_sec; eject_on_paid_usage
// defaults to true.
// REQ-CONF-005: proxy.url sets the upstream route (http/https/socks5 URL,
// "direct", or empty for environment proxies); provider proxy_url overrides it.
// REQ-CONF-006: server supports failover_deadline_sec, stream_idle_timeout_sec,
// pid_file, state_file and watch_config; providers support api_keys, max_in_flight,
// max_requests_per_minute, max_requests_per_day and optional models_url
// (doctor catalog override); models support supports_stream_options,
// stream_idle_timeout_sec and param_dialect (max_tokens -> max_completion_tokens);
// aliases support round_robin, priority and balanced strategies, named budgets,
// ladder fields (tiers, escalate_on, escalation_min_reserve_sec,
// restick_after_escalation), explicit_only, reserve_max_output_tokens and
// context_window/max_output_tokens/supports_tools metadata.
package config
