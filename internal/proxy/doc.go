// Package proxy implements the OpenAI-compatible HTTP gateway of librewrap.
//
// REQ-PROXY-001: POST /v1/chat/completions forwards raw JSON, changing only
// model, stream_options.include_usage (skipped when a model sets
// supports_stream_options: false) and the opt-in per-model param_dialect
// (max_tokens -> max_completion_tokens).
// REQ-PROXY-002: pool aliases use sticky sessions (header, body session fields,
// fingerprint with compaction lineage, client hash), round-robin or priority
// selection, and fail over only before the first meaningful SSE data chunk.
// An exhausted pool returns 429 and never falls back to a paid provider.
// REQ-PROXY-003: direct aliases have one candidate; paid models require budget
// enforcement or a named budget and are denied with 402 before any upstream call.
// Ladder aliases try ordered tiers before the first client byte, escalate only on
// configured technical/exhaustion reasons, never include explicit_only tiers, and
// stop with 402 budget_exhausted on budget denial unless the bound named budget
// sets on_cap: downgrade or warn.
// REQ-PROXY-004: budget is reserved from an upper-bound estimate and committed
// with actual usage (or a char-based estimate) after the response. Named-budget
// reservations are durable ledger v3 (int64 1/10000 units) pending entries
// (fsync + atomic rename, fail-closed); MarkFirstByte lets startup reconciliation
// commit the estimate after a crash. on_cap: downgrade re-dispatches to
// downgrade_to with X-Librewrap-Downgraded-From/To; on_cap: warn allows the
// request with X-Warning.
// REQ-PROXY-005: pool candidates cool down after 429/5xx, capability 4xx or
// pre-first-byte failures with reason classes (rate_limited, timeout,
// capability, upstream_error); provider quota exhaustion opens a provider-wide
// cooldown until reset (capped at 7 days), skipping every model of that provider,
// single-key 401/403 opens a provider-wide key_invalid cooldown, and upstream 402
// billing errors (insufficient_credits/balance) open a billing_blocked cooldown
// capped by max_cooldown_sec. Expired cooldowns clear their stale reason.
// REQ-PROXY-006: chat responses carry X-Request-ID and X-Librewrap-* headers
// (TTFT, tier, escalation reason, downgrade from/to, next reset, budget remaining,
// budget warning at warn_at, X-Warning for on_cap: warn), every early exit
// is logged and recorded, every failed
// attempt emits a structured attempt failed event, and request logs carry a
// single request_id plus last_error_class/last_upstream_status on failure.
// Streaming usage falls back to counting generated delta characters when usage
// is absent; per-model stream_idle_timeout_sec (else server value) aborts stalled
// streams after the first byte, non-client breaks count in stream_breaks and 2
// breaks in 10 minutes cool the candidate.
// REQ-PROXY-007: GET /stats returns a read-only snapshot (uptime, version,
// config_loaded_at, budget status, named_budgets, counters, cooldowns with
// reason/cooling_until, provider_cooldowns, provider_usage with passive rate
// hints, recent_requests ring, unexpected_cost,
// bad_tool_json, quota_exhausted, stream_breaks, provider_keys); it is
// loopback-only unless server.api_key is set and never mutates state.
// GET /metrics exposes the same snapshot (plus guard/cooldown state) as
// Prometheus text under the same access rule.
// REQ-PROXY-008: tools/context capability filtering and failover_deadline_sec
// bound candidate selection; max_in_flight caps per-provider concurrency;
// multi-key providers rotate keys and cool only the failing key index.
// balanced strategy orders within priority tiers by remaining proactive quota
// fraction, then UTC-day provider/model attempt counters (sticky pins stay
// first); proactive provider guards (max_requests_per_minute/day) skip over-limit
// providers before upstream and are shown in /stats.provider_usage.
// REQ-PROXY-009: technical compatibility only; messages are never rewritten.
// unexpected_cost (usage.cost > 0 on a zero-cost pool) and bad_tool_json are
// detected after forwarding without modifying or delaying responses.
// REQ-PROXY-010: POST /admin/reload atomically swaps validated config while
// preserving cooldowns/sticky/keys; semantically identical reloads are skipped
// and changed top-level sections are logged; POST /admin/shutdown triggers
// graceful stop. Both share the /stats access rule.
// REQ-PROXY-011: optional server.state_file persists non-secret operational state
// (balanced load counters, proactive quota windows, active candidate/provider
// cooldowns, key-index cooldown expiries, stream-break timestamps) via atomic
// replace on a 30s dirty loop and shutdown; New restores it while dropping expired
// entries and ignoring corrupt files; no keys/bodies/sticky hashes are written;
// state_file changes require restart.
package proxy
