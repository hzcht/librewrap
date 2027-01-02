# Architecture

## Boundary

librewrap is a local transport gateway between OpenCode (or any OpenAI-compatible
client) and upstream model APIs. It handles routing, budget control, failover and
usage logs; the only persisted operational state is the optional cooldown/quota/load
snapshot, the budget ledger and sticky pins in memory. Task decomposition and code
execution stay in the OpenCode client or CLI tools.

```
OpenCode / client
      │  OpenAI HTTP (JSON, SSE)
      ▼
cmd/librewrap  ──►  internal/proxy  ──►  internal/config
      │               │  │
      │               │  ├─► internal/budget (JSON ledger)
      │               │  └─► internal/netx (per-provider proxy route)
      │               └────► upstream providers (OpenAI-compatible)
      ├─ internal/probe   (manual CLI probe: default / --tools / --stream)
      ├─ internal/doctor  (read-only diagnostics)
      └─ internal/envfile (optional --env-file / reload map)
```

## Budgets and ladders (0.8.0)

- `budget_guard.budgets.<name>` defines independent daily/monthly caps, hard stop and
  day boundary (`local` or `utc`). Aliases bind a budget with `budget: <name>`.
- Ledger v2 keeps per-budget spend plus durable `pending` reservations written with
  fsync + atomic rename before every paid upstream call. A write failure denies the
  call (fail-closed). On startup, pending entries with `first_byte` commit their
  estimate; other pending entries are released.
- A ladder alias (`type: ladder`) lists `tiers` in order. Escalation happens only
  before the first client byte on exhausted pools, capability gaps or context gaps;
  client 4xx errors and budget denials stop the request. Tiers marked
  `explicit_only` (for example `premium`) cannot appear in a ladder. Sticky pins
  move to the escalated tier for the TTL when `restick_after_escalation` is true.
- Per-model `param_dialect` may map `max_tokens` to `max_completion_tokens`; this is
  the only allowed semantic-preserving parameter rename and must stay declared in
  config. `supports_stream_options: false` disables usage injection for a model.

## Packages

| Package | Responsibility |
|---|---|
| `cmd/librewrap` | Flags (`--config`, `--env-file`, `--pid-file`, `--dry-run`, `--stats`), subcommands `serve`, `probe`, `doctor`, `opencode-config`, `init --opencode`, `migrate-budgets`, `route`, `estimate`, `quotas`, `savings`, `drill [--tier cheap|local|all]`, `stop`, `restart`; PID file, config watcher, reload loader, state flush hook, optional `logging.events_file` JSONL tee, serve lifecycle. |
| `internal/config` | Strict YAML, `${ENV}` expansion (with injectable lookup), defaults, validation (proxy routes, capabilities, `api_keys`, provider quotas, strategies, named budgets, ladders, `param_dialect`, reload-safe lookup), alias listing. |
| `internal/netx` | Upstream HTTP transports with explicit proxy routing (`proxy.url`, per-provider `proxy_url`). |
| `internal/budget` | Ledger v2 Reserve/Commit guard: legacy global caps plus named budgets (`budget_guard.budgets`), durable `pending` reservations with fsync + atomic rename and startup reconciliation; live `UpdateLimits`/`SetBudgets`/`SetDayBoundary`. |
| `internal/proxy` | Routes, auth, raw JSON pass-through, candidate selection (`balanced`/`latency`/`cost`/round-robin/priority), ladder escalation (`ladder.go`), named-budget reservation in `handler.go`, health/cooldowns with per-class defaults and jitter, proactive provider guards, failover/deadline, quota classification, multi-key rotation, concurrency caps, SSE relay, usage extraction (including cached prompt tokens), response headers, `/stats` (including `named_budgets`, passive rate hints, cause-split stream breaks, reload status and top-1 concentration), `/admin/*`, persistent state snapshot (`state.go`), schema-privacy tests, request logs. |
| `internal/probe` | CLI probe of zero-cost models (`--tools`, `--stream`); skips paid models; JSON/table output. |
| `internal/doctor` | Read-only diagnostics: config/env names, `GET /models` per provider, local `/healthz` + `/stats`, budget, cold-reserve warnings for unused pool candidates, opencode.jsonc baseURL/alias/limit checks, metadata warnings, stale-binary check. |
| `internal/envfile` | `KEY=VALUE` parser: `Load` (existing env wins) and `ReadMap` (fresh map for reload/doctor). |

## Request flow (`POST /v1/chat/completions`)

1. Middleware assigns `X-Request-ID`; auth (when `server.api_key` is set) returns 401
   `invalid_api_key` and logs `op=auth`.
2. Default `X-Librewrap-Attempts: 0` and `X-Librewrap-Cost: 0`. Body is read (≤16 MiB) and
   decoded to a generic map with `json.Number`; every early exit is logged and
   recorded in `recent_requests`.
3. Resolve alias (404 `model_not_found`).
4. Compute sticky key: configured header, body `prompt_cache_key`/`user`,
   `metadata.session_id`/`conversation_id`, conversation fingerprint (with lineage
   match across compaction), then client hash. Source names are logged once per alias
   and counted per request in `/stats.sticky_source_counts` and
   `librewrap_sticky_source_total{source=...}`.
5. Candidate selection:
   - Per-request routing metadata: `X-Librewrap-Only-Providers` and
     `X-Librewrap-Exclude-Providers` filter pool/direct candidates by provider
     before selection (exclude wins; if everything is excluded return 400
     `provider_filtered_out`); `X-Librewrap-Fallback: none` keeps only the first
     selected pool candidate and suppresses ladder escalation for that request.
     Filtering a pinned provider drops the pin and the next success re-pins.
   - Sticky pin moves to the front when present; otherwise `round_robin` rotates
     candidates, `priority` keeps config order, `balanced` later orders within
     each priority tier by highest remaining proactive quota fraction, then fewest
     UTC-day provider attempts, fewest model attempts, stable config order;
     `latency` orders by lowest observed average provider TTFT (providers without
     samples stay after measured ones in config order); `cost` orders by catalog
     input price, then output price, unknown prices last, then balanced-style
     headroom/load tie-breaks; `p2c` repeatedly draws two candidates and promotes
     the better observed success/TTFT; `headroom` orders by leftover quota
     fraction times (1 - in-flight fraction); `reset-aware` tie-breaks equal
     headroom by the nearest known minute/day/passive rate-limit reset. With `sticky.mode: rendezvous`,
     live candidates are ordered by descending `sha256(sessionKey|provider|model)`
     rendezvous score instead of strategy/pin order, and no pin state is stored.
   - For pools with `pool_health` enabled, drop cooling candidates; if none remain
     return 429/502 with `Retry-After` from the earliest cooldown and skip upstream.
   - Drop providers over their proactive `max_requests_per_minute`/
     `max_requests_per_day` guard; if all are blocked return 429
     `free_pool_exhausted` with `Retry-After` (earliest reset) and `attempts=0`.
   - Apply strategy ordering (`balanced`/`latency`/`cost`/`p2c`/`headroom`; skipped
     for the pinned first entry; `rendezvous` sticky replaces it with stateless
     hash order), then
     `fallback_policy.max_retries` (nil = all), then soft-deprioritize providers with
     a recent 429/401/403/5xx/transport issue for 30s without removing candidates.
   - `planChat` filters by technical capabilities (tools support when the request has
     `tools`, `context_window` vs conservative estimate), and fails fast 400
     `no_tools_capable_model` / `context_length_exceeded` when no candidate fits
     (never trimming messages).
6. Before any paid upstream call, reserve the upper-bound estimate: aliases bound
   with `budget: <name>` write a durable `pending` entry to ledger v3 (fsync +
   atomic rename, int64 1/10000 currency units; v2 float ledgers migrate on load)
   under the request ID; a write error denies the call (fail-closed). Legacy
   `budget_guard_enforced: true` aliases without a named budget use the in-memory
   global guard. Denial returns 402 before any upstream call and before a
   named-budget ladder tier is attempted. Named budgets may set `on_cap:
   block|downgrade|warn`: `block` (default) denies; `downgrade` (with
   `downgrade_to`) re-dispatches the request to a cheaper non-`explicit_only`
   alias; `warn` allows the request internally with `X-Warning` and
   `X-Librewrap-Budget-Warning` instead of denying it.
7. Try candidates in a mutable pending queue bounded by `failover_deadline_sec`
   (pre-first-token phase only):
   - Before an attempt, the proactive provider quota guard atomically consumes a
     minute/day slot; a concurrent block skips the provider for this request.
   - Provider concurrency semaphore (`max_in_flight`) waits within the remaining
     deadline and logs `queued_wait_ms` when it waited.
   - Multi-key providers pick a healthy key round-robin (`api_keys` + `api_key`);
     429/401/403 cools only that key index and retries the same candidate with
     another healthy key before moving on.
   - Each provider uses its own HTTP client: `provider.proxy_url`, else `proxy.url`,
     else environment proxy settings (`direct` disables proxying).
   - Request maps are cloned per attempt; only `model` (`upstream_name`),
     `stream_options.include_usage` (skipped when the model sets
     `supports_stream_options: false` or usage injection is disabled) and the
     opt-in per-model `param_dialect` (`max_tokens` → `max_completion_tokens`) are
     rewritten. Prompt content is never touched.
   - Non-stream: read the full response before writing. Pre-first-byte failures are
     classified (`classifyFailure`): 401/403 skip the provider's remaining candidates;
     408/429/5xx/`retry_on_status`/capability-4xx retry (including 413
     request-too-large / TPM / TPD size limits); quota responses open a
     provider-wide `quota_exhausted` cooldown until reset (≤7d), skip every model of
     that provider and skip it for the current request; single-key 401/403 opens a
     provider-wide `key_invalid` cooldown; generic non-retryable upstream errors are
     relayed unchanged. Every failed attempt emits one `attempt failed` JSON log line
     with provider/model/status/class/duration_ms/retry_after/reset_delay_sec.
   - On 429, 5xx, transport/timeout, 401/403 or quota, other providers' remaining
     candidates are tried before the failing provider's remaining candidates
     (`otherProvidersFirst`); same-provider candidates stay queued as last resort
     unless the provider is skipped entirely (401/403/quota).
   - Stream: waiting for response headers and then for the first meaningful SSE
     `data:` line (comments, keepalives, blank lines, non-data lines and `[DONE]`
     do not count) is bounded by the remaining failover deadline; the first-token
     wait is `min(first_token_timeout_sec, remaining)`. An alias or pool entry
     `max_ttft_sec > 0` overrides the first-token wait (pool entry wins over alias)
     and is not clipped by the failover deadline, for slow reasoning models. Fail before
     headers and the next candidate is tried; after the first write errors pass
     through and the failover deadline no longer applies. After the first chunk each
     read is bounded by the model's `stream_idle_timeout_sec` when set, else
     `server.stream_idle_timeout_sec`; an idle timeout closes the stream without
     retrying. Mid-stream errors are classified by cause (`client_cancel`,
     `upstream_eof`, `upstream_reset`, `idle_timeout`, `write_error`, `other`);
     non-client breaks increment real `stream_breaks` by cause and 2 breaks within
     10 minutes cool the candidate down (`timeout`/`upstream_error`). Client stops
     increment `client_cancels` and the per-provider cancel ratio instead.
   - Before writing, set `X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
     `X-Librewrap-Cost` (reserved estimate), `X-Librewrap-Tier` (budget name, `free`,
     `auto` or `direct`), `X-Librewrap-Escalated`/`X-Librewrap-Escalation-Reason`
     on ladders, `X-Librewrap-Downgraded-From`/`X-Librewrap-Downgraded-To` on
     `on_cap: downgrade`, `X-Librewrap-Budget-Remaining` on limited named budgets,
     `X-Warning`/`X-Librewrap-Budget-Warning` at/over an `on_cap: warn` cap,
     `X-Librewrap-Next-Reset` when a cooldown reset delay is known, and
     `X-Librewrap-TTFT-Ms` once known. Successful responses cache passive
     `X-RateLimit-Remaining`/`X-RateLimit-Reset` headers for `/stats.provider_usage`.
   - Health updates: only a 2xx success resets the streak; 429/5xx/capability failures
     open/park a cooldown; other 4xx responses are neutral. Cooldown reasons are
     `quota_exhausted`, `rate_limited`, `timeout`, `capability`, `upstream_error` and
     `key_invalid`; expired entries show `cooling: false` and an empty reason.
8. On success: commit actual cost against the reservation (trusted `usage.cost` when
   `trust_usage_cost` is on, else local prices; missing stream usage falls back to
   `chars_div_4` over delta characters, non-stream to relayed bytes); a named-budget
   reservation is replaced by actual spend and its pending entry removed, and
   `MarkFirstByte` persists the `first_byte` flag once bytes start so a crash
   reconciliation commits the estimate instead of releasing it. Update the sticky pin with lineage,
   detect `unexpected_cost` (`usage.cost > 0` on pool candidates → warn, counter,
   optional ejection cooldown), count `bad_tool_json` (validated after forwarding,
   capped at 1 MiB accumulator) and `bad_tool_delta` (streamed tool_call deltas
   missing id/name on first appearance), and log one line with request metadata +
   route label.
   Bodies and keys are never logged.
9. On exhaustion, return 429 `free_pool_exhausted` if any 429/quota was seen or the
   last failure was 429 (Retry-After forwarded/derived), otherwise 502
   `upstream_unavailable`.

### Ladder aliases (`type: ladder`)

A ladder resolves `tiers` in order before the first client byte. Before each tier
it checks the remaining failover deadline and, after the first tier,
`escalation_min_reserve_sec` (minimum deadline seconds that must remain to start
the next tier). Tiers marked `explicit_only` or `type: ladder` are rejected by
config validation; the last tier's bound budget must have `hard_stop: true`.
Escalation reasons are restricted by `escalate_on` (default `pool_exhausted`,
`candidates_exhausted`, `capability_gap`, `context_gap`; `client_error` and
`budget_exhausted` are never allowed):

1. All candidates cooling/over proactive quota, capability or context mismatch:
   the tier is skipped and the next tier is tried (no upstream call for that tier).
2. Upstream attempts run with error writing disabled; each failed tier releases its
   named-budget reservation. Errors after the first client byte are returned
   without escalation.
3. Paid tiers reserve their named budget per attempt. Budget denial stops the
   ladder immediately and returns the configured 402 `budget_exhausted` API error;
   no later tier is tried.
4. On success `X-Librewrap-Tier` names the winning tier and `X-Librewrap-Escalated:
   true` plus `X-Librewrap-Escalation-Reason` are set. When
   `restick_after_escalation` is true the sticky pin is stored on the ladder alias;
   otherwise it is not re-pinned. Existing pins move the matching tier to the front
   on later requests (`orderedLadderTiers`).
5. When every allowed tier fails, the terminal response is 429/502 from
   `exhaustedResult` (with `Retry-After`/`X-Librewrap-Next-Reset` when known) or the
   capability 400 if no upstream failure was seen.

## Reload and lifecycle

- `serverState{cfg, clients, provSem, loadedAt}` lives behind `atomic.Pointer`.
  Requests snapshot it once; `/admin/reload` builds a new state and swaps it after
  validation. `Reload` rejects `server.listen`, `budget_guard.storage_path`,
  currency and `server.state_file` changes, applies budget limits/day boundary/named
  budgets via `Guard.UpdateLimits`/`SetDayBoundary`/`SetBudgets`, preserves
  cooldowns/sticky pins/keys and rebuilds provider clients and semaphores.
- `cmd/librewrap serve` listens first, then writes `server.pid_file`; on shutdown it
  removes the file only if it contains its own PID. `/admin/shutdown` triggers the
  same graceful shutdown path as a signal.
- `librewrap stop`/`restart` verify `/healthz` reports `service: "librewrap"`, call
  `/admin/shutdown`, wait for health to fail, and `restart` spawns a detached process
  with logs appended next to the PID file and waits for `/healthz` to become healthy.
- With `watch_config: true`, a goroutine polls config/.env mtime+size every 1s with
  a ~500ms stability debounce and reloads once per modification; semantically
  identical configs are skipped (`config reload skipped`, `no_changes`), successful
  reloads log changed top-level sections, and rejected configs keep the old state
  until the next change. Reload reads `.env` fresh (file wins over process env) so
  rotated keys apply; startup keeps existing-env-wins semantics. Reload outcomes
  are counted as `ok`/`rejected`/`skipped` in `librewrap_config_reloads_total` and
  `/stats.config_reloads`; the latest rejection reason is retained in
  `/stats.last_reload.last_error` (cleared on success).
- All lifecycle logs are JSON/console through slog; shutdown timeout is logged as a
  warning and remaining connections are force-closed instead of printing plain text.
  Optional `logging.events_file` appends the same structured records as JSONL to a
  local file (mode 0600) while keeping the primary stderr output.
- With `server.state_file` set, `New` loads the operational snapshot (missing,
  corrupt or unsupported version logged and ignored; expired entries dropped) and
  `serve` runs a 30s dirty-flush loop plus a final flush on shutdown. Persisted:
  balanced UTC-day load counters, proactive quota windows, active candidate/provider
  cooldowns, active key-index cooldown expiries and active stream-break timestamps
  (atomic temp+rename, 0600). Key cooldowns persist only `provider`, `index` and
  `until`, never key values or hashes. Never persisted: API keys, bodies/prompts,
  sticky pins/lineage hashes. `state_file` changes require restart; hot reload
  preserves memory state.

## Stats endpoint (`GET /stats`)

Assembled per request: `uptime_sec`, `version`, `started_at`, `config_loaded_at`,
`budget` from `Guard.Status()`, `named_budgets` (per named budget spend, limits and
reservations), comparable alias/provider counters (`requests`,
`errors`, `attempts`, tokens, `cached_prompt_tokens`, cost, `rate_limits`, TTFT
sums/count, `bad_tool_json`, `bad_tool_delta`, `unexpected_cost`, `quota_exhausted`,
`stream_breaks`, `client_cancels`), sorted cooldowns (including `reason` and `cooling_until`),
`provider_cooldowns` (active provider-wide quota/key-invalid cooldowns),
`key_usage` (per-provider daily attempt/request/token/cost counters by key index;
key values and hashes are never exposed), `policy_blocked_total` / per-counter
`policy_blocked` (local budget 402s, separate from upstream failures),
`cancelled_cost_total` / per-counter `cancelled_cost` (cost of successful
client-cancelled streams), fresh-prompt decomposition (`fresh_prompt_tokens` in
recent requests/logs; cached tokens are a subset of prompt tokens),
`provider_usage` (proactive quota limits/usage/reset countdowns plus passive
`rate_limit_remaining`/`rate_limit_reset` hints), newest-first 50-entry
`recent_requests` ring (no bodies/keys, includes `stream_break` and
`stream_break_cause`), `unexpected_cost` totals, `bad_tool_json_total`,
`bad_tool_delta_total`, `quota_exhausted_total`, `stream_breaks_total` (non-client breaks),
`stream_breaks_by_cause`, `client_cancels_total`, `cached_prompt_tokens_total`,
`sticky_source_counts`, `config_reloads`/`last_reload`, `provider_top1`/
`provider_top1_share` and `provider_keys` (total/cooling counts only). Access is
loopback-only when `server.api_key` is unset, otherwise bearer-protected. `/stats`,
`/metrics` and `/admin/*` share the same access rule and never mutate config,
budget or counters.

## Metrics endpoint (`GET /metrics`)

Prometheus text exposition (`text/plain; version=0.0.4`) built from the same
snapshot as `/stats`, read-only under the same loopback/bearer rule. Families:
`librewrap_build_info`, `librewrap_uptime_seconds`, global unexpected-cost/bad-tool/
quota-exhausted/stream-break totals (`stream_breaks_total` labeled by `cause` plus
unlabeled `stream_breaks_real_total`), cached prompt token total, sticky-source
counts, config reload outcomes, `provider_top1_share`, per-alias and per-provider
request/error/attempt/token/cached-token/cost/TTFT counters, per-provider client
cancel totals and ratios, provider key pool totals/cooling, active candidate and
provider cooldowns with retry-after seconds, provider proactive quota
usage/limits/reset countdowns, global and named budget spend/reserved/limits.
Labels escape backslashes, newlines and quotes; no keys, bodies or prompts are
included.

## Invariants

- Zero-cost pools reject paid models unless the alias binds a named
  `budget_guard.budgets` entry; paid direct aliases require
  `budget_guard_enforced: true` or a named budget and no fallback.
- No silent paid fallback and no automatic switch to `librewrap/premium`; ladders
  stop at explicitly configured budget-capped tiers and `explicit_only` aliases can
  never participate in a ladder. An exhausted pool/ladder returns an error pointing
  at Retry-After or an explicit switch.
- Failover stops at the first client-visible stream write; the failover deadline
  bounds only the pre-first-byte phase.
- Messages are never trimmed, summarized or rewritten; only model, stream usage
  injection (opt-out per model) and the declared `param_dialect` rename are applied
  to the upstream body. Capability filtering removes candidates, not content.
- Pool cooldown only filters zero-cost pool candidates; direct aliases are never
  filtered. An expired cooldown is a half-open probe and only 2xx clears it.
  First-failure cooldowns are per class (429 15s, 5xx 60s, network/timeout 90s),
  double per consecutive failure, cap at `max_cooldown_sec`, and apply downward
  jitter (`pool_health.jitter`, default 0.2; 0 disables; Retry-After is not jittered).
- Preflight input estimates use the LLM0 message-framing formula
  `sum(len(role) + len(content) + 4) / 4`, falling back to raw-body `bytes/4`.
  Persisted ledger/state/recent-request schemas are checked with reflection tests
  so no body-capable field (byte slice, interface, non-allowlisted string) can be
  added silently.
- Quota cooldowns are provider-wide across requests: every model/key of the provider
  is skipped until the reported reset (capped at 7 days); single-key 401/403 cools the
  provider as `key_invalid`. Both are exposed in `/stats.provider_cooldowns`. When a
  quota error carries no reset hint, the cooldown doubles from `max_cooldown_sec` up
  to the 7-day quota cap on each failure (reset-canary: one half-open probe per
  growing window instead of short-cycle retries).
- Named-budget 402 responses carry `Retry-After` until the binding day/month
  rollover, `X-Librewrap-Next-Reset`, and spent/cap details; request logs record
  `cached_prompt_tokens` and `fresh_prompt_tokens` as a decomposition of
  `prompt_tokens` (cached is a subset, never additive). Local cost calculation
  uses optional `cost_per_1m_cached_input` for cache hits (falling back to
  `cost_per_1m_input`); reservation remains full-price upper bound.
- `X-Librewrap-Cost` is an upper-bound estimate in `budget_guard.currency`; final cost is
  in logs and the ledger. `X-Librewrap-Budget-Warning` is advisory (spend+reserved >=
  `warn_at`) and never changes admission; `/metrics` exposes `*_used_ratio` and
  `*_warning` gauges, `doctor` and `quotas` show the same threshold.
- Named budgets may set `on_cap: block` (default), `downgrade` or `warn`.
  `downgrade` requires `hard_stop: true` and `downgrade_to`, re-dispatches to the
  target alias with `X-Librewrap-Downgraded-From/To`, and validation guarantees
  the target exists, is not `explicit_only`, is not more expensive and does not
  form a cycle. `warn` lets a cap-exceeding request proceed with `X-Warning` and
  is still fail-closed on ledger write errors. Ledger v3 stores int64
  1/10000-currency units and migrates v2 float ledgers on load.
- `route --file` / `PreviewRoute` is read-only: it reuses candidate selection,
  capability filtering and budget math without upstream calls, ledger writes, RR
  advancement or sticky mutation; `estimate --all-tiers` prints all aliases/tiers.
  When a model configures a discounted `cost_per_1m_cached_input`, a tier also
  reports `cold_prefix_penalty` (full input vs cached input discount on the input
  estimate) as the cold-cache cost of switching to that tier.
- `librewrap probe` and `librewrap doctor` run outside the request path and never call paid
  chat completions or change config, ledger or routing state.
- `/stats` and `/metrics` are read-only; counters and recent requests live in memory
  under a mutex.
- Named-budget reservation is synchronous and durable (fsync + atomic rename) before
  the paid call, released or committed exactly once, and fail-closed on ledger write
  errors. Pending reservations survive crashes and are reconciled at startup
  (`first_byte` commits the estimate, others are released). A periodic hourly
  reconcile loop rebuilds in-memory reservations from durable pending entries and
  logs drift without releasing active reservations. The ledger is replaced
  atomically under a mutex; pending reservations are keyed by request ID.
- Streaming first-token wait is reset by reasoning-only SSE deltas; the first
  substantive content/refusal/tool-call delta completes it. The pre-token
  reasoning lines are relayed with the first substantive line.
- Provider currencies must match `budget_guard.currency`; no FX conversion.
- Upstream routing is explicit per provider: `proxy_url`, then global `proxy.url`;
  `"direct"` disables proxying and empty follows environment proxy variables. The
  same route applies to `librewrap probe` and `librewrap doctor` (labels only in output).
- Secrets appear only as `${ENV}` references or `keyring:service/account`
  references (including every `api_keys` element); literal keys fail at config
  load. Keyring references resolve through the OS credential store (Windows
  Credential Manager, macOS Keychain, Linux `secret-tool`), and `doctor` warns
  when the backend is unavailable. Key values/hashes are never logged or exposed.
  Per-key `/stats.key_usage` reports only key indices, daily attempts/requests,
  tokens and cost. Official API keys only: no subscription/OAuth routing, shared
  keys or relay backends. Release artifacts are checksummed and build-provenance
  attested in CI.
  Loopback providers may omit `api_key`; non-retryable upstream error bodies are
  scrubbed of credential patterns/current key before relay (success bodies untouched).
- Providers normally require an API key reference; loopback local providers may
  omit it, and public endpoints without key issuance require the explicit
  `keyless: true` opt-in (no `Authorization` header is sent).
- Optional local tier: a loopback OpenAI-compatible provider with `runtime:
  ollama|lmstudio|llamacpp` (runtime requires loopback base_url) and an explicit
  direct alias; tools/SSE are verified by probe, no automatic free-pool insertion.
  `tokens.txt`, `.env`, `config.yaml` and `data/` are gitignored.

## Failure semantics

| Condition | Result |
|---|---|
| Non-retryable upstream status (e.g. generic 400) | Relayed unchanged, no failover; intermediate 4xx does not reset health. |
| Retryable status or capability 400/404/413/422 | Next candidate (other providers first on 429/5xx/transport/401/403/quota); candidate cooldown on 429/5xx/capability/quota; none left → 429 when a 429/quota was seen, else 502. |
| Provider over proactive minute/day limit | Provider skipped before upstream; `/stats.provider_usage` shows usage/reset; all blocked → 429 `free_pool_exhausted` with `Retry-After`, `attempts=0`. |
| Provider quota exhausted | Provider-wide `quota_exhausted` cooldown until reset (≤7d), all models of that provider skipped across requests, other providers tried first. |
| Upstream 402 billing error (`insufficient_credits`/balance) | Provider/candidate `billing_blocked` cooldown capped by `max_cooldown_sec` (key is valid; account needs billing attention); visible in `/stats`, `/metrics` and `doctor`. |
| 401/403, multi-key provider | Key index cooled; retry with another healthy key of same provider, else skip provider for this request. |
| 401/403, single-key provider | Provider-wide `key_invalid` cooldown (capped by `max_cooldown_sec`); remaining provider candidates skipped. |
| Network/timeout/first-chunk failure before write | Next candidate within failover deadline (other providers first, same provider last resort); candidate enters cooldown (`timeout`/`upstream_error`); deadline expiry → 502/429 exhaustion. |
| Failure after first stream write | Passed through; counted as `stream_breaks` unless client-canceled/write error; 2 non-client breaks in 10min cool the candidate; result is accounted and pinned. |
| Stream idle after first chunk | Closed after `stream_idle_timeout_sec` without retry; counted as `stream_breaks` with `timeout` class. |
| All pool candidates cooling | 429 `free_pool_exhausted` (or 502 if no 429 was seen) with `Retry-After` and `X-Librewrap-Next-Reset` when known; no upstream call. |
| Capability mismatch (tools/context) | 400 before budget reserve and upstream; recorded in logs/recent requests. |
| Budget reservation denied | 402 with configured `type` and `message`; named-budget aliases and ladders use error code `budget_exhausted`. Ledger write failure denies the same way (fail-closed). `on_cap: downgrade` re-dispatches to `downgrade_to` instead; `on_cap: warn` allows with `X-Warning`. |
| Ladder tier unavailable / capability or context gap | Before the first client byte and when allowed by `escalate_on`, the next tier is tried; otherwise the tier failure or capability 400 is returned. |
| Ladder budget denied | Stops escalation immediately with 402 `budget_exhausted`; no later tier is called. |
| Ladder failure after first byte | Returned as-is; no escalation; the tier reservation is committed/released once. |
| Invalid reload (config/env) | 400 `config_reload_rejected`, old config stays active. |
| Client disconnect | Request context cancels upstream; reservation is released before any write, otherwise actual or estimated usage is committed. |

## Testing

- `httptest` unit/integration tests cover failover, classification and exhaustion
  paths, quota cooldown and provider skip, balanced/proactive quotas, provider
  reordering/deprioritization, capability filtering, multi-key rotation and
  all-cooling, `max_in_flight`, failover deadline, legacy and named-budget
  reserve/commit/reconcile, ledger v2→v3 integer migration and drift-free
  summing, named-budget `on_cap` downgrade/warn, ladder escalation/budget denial/`escalate_on`/min-reserve
  and first-byte behavior, `param_dialect`/`supports_stream_options`/per-model idle
  timeout, passive rate hints, sticky/body session keys and compaction lineage,
  round-robin/priority/balanced/latency/cost/p2c/headroom, rendezvous sticky,
  reasoning-reset first-token wait, per-request provider filter and
  fallback-none headers, per-key usage `/stats` counters, periodic reservation
  reconciliation, per-class cooldowns and jitter,
  message-framing input estimates, persisted-schema privacy allowlists,
  stream timing/errors, usage fallback, unexpected
  cost, bad tool JSON, TTFT/recent stats, reload/shutdown/auth, explicit proxy
  routing, persistent state round-trips (including key-index cooldown expiries),
  Prometheus `/metrics` output/access, config validation, env-file map/fresh reload,
  probe modes, doctor opencode and default-model-bypass checks, opencode-config,
  `init --opencode` JSONC merge/backup/idempotency/dry-run, `migrate-budgets`
  comment-preserving migration/backup, `billing_blocked` classification/cooldowns,
  `route --file` preview, budget soft-warning header/gauges, fuzz seeds for JSONC/
  quota parsers/ledger, local keyless loopback provider, error-body redaction,
  estimate/quotas/savings CLI, PID/stop/restart helper process flows and watcher
  reload. GitHub Actions (`ci.yml`) runs gofumpt, build/vet, tests with `-race` on
  Ubuntu, coverage artifact upload, lint, gosec, govulncheck, deadcode and gitleaks
  on every push/PR.
- Manual checks: run `librewrap probe --tools --stream` and `librewrap doctor`; provider
  verification notes live in `docs/FREE_MODELS.md`.
- `go test -race` needs cgo/gcc; run in WSL or `.github/workflows/ci.yml`.

## Extension points

- New providers and free models are config-only, provided they are OpenAI-compatible.
- New providers/models and local guards are config-only. Manual probing is
  `librewrap probe`, diagnostics are `librewrap doctor`, read-only runtime snapshots
  are `GET /stats` and Prometheus `GET /metrics`, and the budget ledger is printed by
  `--stats`.
