// Package config loads, defaults and validates librewrap YAML configuration.
//
// REQ-CONF-001: strict YAML (unknown fields rejected) with ${ENV} references
// for every secret (api_key and every api_keys element); literal keys are
// rejected at load time. LoadWithLookup/ParseWithLookup accept an injectable
// lookup for fresh-.env hot reload and diagnostics.
// REQ-CONF-002: pools may contain zero-cost models only; paid models require
// a direct alias with budget_guard_enforced and with fallback disabled.
// REQ-CONF-003: provider currencies must equal budget_guard.currency (no FX).
// REQ-CONF-004: pool_health defaults to enabled with base/max cooldowns and
// validates that max_cooldown_sec >= base_cooldown_sec; eject_on_paid_usage
// defaults to true.
// REQ-CONF-005: proxy.url sets the upstream route (http/https/socks5 URL,
// "direct", or empty for environment proxies); provider proxy_url overrides it.
// REQ-CONF-006: server supports failover_deadline_sec, stream_idle_timeout_sec,
// pid_file, state_file and watch_config; providers support api_keys, max_in_flight,
// max_requests_per_minute, max_requests_per_day and optional models_url
// (doctor catalog override); aliases support round_robin, priority and balanced
// strategies plus context_window/max_output_tokens/supports_tools metadata.
package config
