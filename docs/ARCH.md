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

## Packages

| Package | Responsibility |
|---|---|
| `cmd/librewrap` | Flags (`--config`, `--env-file`, `--pid-file`, `--dry-run`, `--stats`), subcommands `probe`, `doctor`, `opencode-config`, `stop`, `restart`; PID file, config watcher, reload loader, state flush hook, serve lifecycle. |
| `internal/config` | Strict YAML, `${ENV}` expansion (with injectable lookup), defaults, validation (proxy routes, capabilities, `api_keys`, provider quotas, strategies, reload-safe lookup), alias listing. |
| `internal/netx` | Upstream HTTP transports with explicit proxy routing (`proxy.url`, per-provider `proxy_url`). |
| `internal/budget` | Reserve/commit guard with persistent daily/monthly ledger; live `UpdateLimits`. |
| `internal/proxy` | Routes, auth, raw JSON pass-through, candidate selection (`balanced`/round-robin/priority), health/cooldowns, proactive provider guards, failover/deadline, quota classification, multi-key rotation, concurrency caps, SSE relay, usage extraction, response headers, `/stats`, `/admin/*`, persistent state snapshot (`state.go`), request logs. |
| `internal/probe` | CLI probe of zero-cost models (`--tools`, `--stream`); skips paid models; JSON/table output. |
| `internal/doctor` | Read-only diagnostics: config/env names, `GET /models` per provider, local `/healthz` + `/stats`, budget, opencode.jsonc baseURL/alias/limit checks, metadata warnings, stale-binary check. |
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
   match across compaction), then client hash. Source names are logged once per alias.
5. Candidate selection:
   - Sticky pin moves to the front when present; otherwise `round_robin` rotates
     candidates, `priority` keeps config order, and `balanced` later orders by
     priority tier, fewest UTC-day provider attempts, fewest model attempts, stable
     config order.
   - For pools with `pool_health` enabled, drop cooling candidates; if none remain
     return 429/502 with `Retry-After` from the earliest cooldown and skip upstream.
   - Drop providers over their proactive `max_requests_per_minute`/
     `max_requests_per_day` guard; if all are blocked return 429
     `free_pool_exhausted` with `Retry-After` (earliest reset) and `attempts=0`.
   - Apply `balanced` ordering (skipped for the pinned first entry), then
     `fallback_policy.max_retries` (nil = all), then soft-deprioritize providers with
     a recent 429/401/403/5xx/transport issue for 30s without removing candidates.
   - `planChat` filters by technical capabilities (tools support when the request has
     `tools`, `context_window` vs conservative estimate), and fails fast 400
     `no_tools_capable_model` / `context_length_exceeded` when no candidate fits
     (never trimming messages).
6. For enforced-budget aliases, reserve the upper-bound estimate; denial returns 402
   before any upstream call.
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
   - Request maps are cloned per attempt; only `model` (`upstream_name`) and
     `stream_options.include_usage` are rewritten.
   - Non-stream: read the full response before writing. Pre-first-byte failures are
     classified (`classifyFailure`): 401/403 skip the provider's remaining candidates;
     408/429/5xx/`retry_on_status`/capability-4xx retry; quota responses open a
     provider-wide `quota_exhausted` cooldown until reset (≤7d), skip every model of
     that provider and skip it for the current request; single-key 401/403 opens a
     provider-wide `key_invalid` cooldown; generic non-retryable upstream errors are
     relayed unchanged. Every failed attempt emits one `attempt failed` JSON log line
     with provider/model/status/class/duration_ms/retry_after/reset_delay_sec.
   - On 429, 5xx, transport/timeout, 401/403 or quota, other providers' remaining
     candidates are tried before the failing provider's remaining candidates
     (`otherProvidersFirst`); same-provider candidates stay queued as last resort
     unless the provider is skipped entirely (401/403/quota).
   - Stream: wait for the first meaningful SSE `data:` line (comments, keepalives,
     blank lines, non-data lines and `[DONE]` do not count) within
     `min(first_token_timeout_sec, remaining failover deadline)`. Fail before headers
     and the next candidate is tried; after the first write errors pass through and
     the failover deadline no longer applies. After the first chunk each read is
     bounded by `stream_idle_timeout_sec`; an idle timeout closes the stream without
     retrying. Non-client mid-stream errors (excluding `context canceled` and client
     write failures) emit a structured warning and increment `stream_breaks`; 2
     breaks within 10 minutes cool the candidate down (`timeout`/`upstream_error`).
   - Before writing, set `X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
     `X-Librewrap-Cost` (reserved estimate) and `X-Librewrap-TTFT-Ms` once known.
   - Health updates: only a 2xx success resets the streak; 429/5xx/capability failures
     open/park a cooldown; other 4xx responses are neutral. Cooldown reasons are
     `quota_exhausted`, `rate_limited`, `timeout`, `capability`, `upstream_error` and
     `key_invalid`; expired entries show `cooling: false` and an empty reason.
8. On success: commit actual cost (trusted `usage.cost` when `trust_usage_cost` is on,
   else local prices; missing stream usage falls back to `chars_div_4` over delta
   characters, non-stream to relayed bytes), update the sticky pin with lineage,
   detect `unexpected_cost` (`usage.cost > 0` on pool candidates → warn, counter,
   optional ejection cooldown), count `bad_tool_json` (validated after forwarding,
   capped at 1 MiB accumulator), and log one line with request metadata + route label.
   Bodies and keys are never logged.
9. On exhaustion, return 429 `free_pool_exhausted` if any 429/quota was seen or the
   last failure was 429 (Retry-After forwarded/derived), otherwise 502
   `upstream_unavailable`.

## Reload and lifecycle

- `serverState{cfg, clients, provSem, loadedAt}` lives behind `atomic.Pointer`.
  Requests snapshot it once; `/admin/reload` builds a new state and swaps it after
  validation. `Reload` rejects `server.listen`, `budget_guard.storage_path`,
  currency and `server.state_file` changes, applies budget limits via
  `Guard.UpdateLimits`, preserves cooldowns/sticky pins/keys and rebuilds provider
  clients and semaphores.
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
  rotated keys apply; startup keeps existing-env-wins semantics.
- All lifecycle logs are JSON/console through slog; shutdown timeout is logged as a
  warning and remaining connections are force-closed instead of printing plain text.
- With `server.state_file` set, `New` loads the operational snapshot (missing,
  corrupt or unsupported version logged and ignored; expired entries dropped) and
  `serve` runs a 30s dirty-flush loop plus a final flush on shutdown. Persisted:
  balanced UTC-day load counters, proactive quota windows, active candidate/provider
  cooldowns and active stream-break timestamps (atomic temp+rename, 0600). Never
  persisted: API keys, bodies/prompts, sticky pins/lineage hashes, key-index
  cooldowns. `state_file` changes require restart; hot reload preserves memory state.

## Stats endpoint (`GET /stats`)

Assembled per request: `uptime_sec`, `version`, `started_at`, `config_loaded_at`,
`budget` from `Guard.Status()`, comparable alias/provider counters (`requests`,
`errors`, `attempts`, tokens, cost, `rate_limits`, TTFT sums/count, `bad_tool_json`,
`unexpected_cost`, `quota_exhausted`, `stream_breaks`), sorted cooldowns (including
`reason` and `cooling_until`), `provider_cooldowns` (active provider-wide quota/
key-invalid cooldowns), `provider_usage` (proactive quota limits/usage/reset
countdowns), newest-first 50-entry `recent_requests` ring (no bodies/keys,
includes `stream_break`), `unexpected_cost` totals, `bad_tool_json_total`,
`quota_exhausted_total`, `stream_breaks_total` and `provider_keys` (total/cooling
counts only). Access is loopback-only when `server.api_key` is unset, otherwise
bearer-protected. `/stats` and `/admin/*` share the same access rule and never
mutate config, budget or counters.

## Invariants

- Pools contain zero-cost models only; paid models need a `direct` alias with
  `budget_guard_enforced: true` and fallback disabled.
- No silent paid fallback and no automatic switch to `librewrap/premium`; an exhausted
  pool returns an error pointing at Retry-After or an explicit switch.
- Failover stops at the first client-visible stream write; the failover deadline
  bounds only the pre-first-byte phase.
- Messages are never trimmed, summarized or rewritten; only model and stream usage
  injection are rewritten. Capability filtering removes candidates, not content.
- Pool cooldown only filters zero-cost pool candidates; direct aliases are never
  filtered. An expired cooldown is a half-open probe and only 2xx clears it.
- Quota cooldowns are provider-wide across requests: every model/key of the provider
  is skipped until the reported reset (capped at 7 days); single-key 401/403 cools the
  provider as `key_invalid`. Both are exposed in `/stats.provider_cooldowns`.
- `X-Librewrap-Cost` is an upper-bound estimate in `budget_guard.currency`; final cost is
  in logs and the ledger.
- `librewrap probe` and `librewrap doctor` run outside the request path and never call paid
  chat completions or change config, ledger or routing state.
- `/stats` is read-only; counters and recent requests live in memory under a mutex.
- Budget reservation is synchronous before the call and released or committed exactly
  once. `Reserve` is fail-closed; the ledger is replaced atomically under a mutex.
- Provider currencies must match `budget_guard.currency`; no FX conversion.
- Upstream routing is explicit per provider: `proxy_url`, then global `proxy.url`;
  `"direct"` disables proxying and empty follows environment proxy variables. The
  same route applies to `librewrap probe` and `librewrap doctor` (labels only in output).
- Secrets appear only as `${ENV}` references (including every `api_keys` element);
  literal keys fail at config load. Key values/hashes are never logged or exposed.
  `tokens.txt`, `.env`, `config.yaml` and `data/` are gitignored.

## Failure semantics

| Condition | Result |
|---|---|
| Non-retryable upstream status (e.g. generic 400) | Relayed unchanged, no failover; intermediate 4xx does not reset health. |
| Retryable status or capability 400/404/413/422 | Next candidate (other providers first on 429/5xx/transport/401/403/quota); candidate cooldown on 429/5xx/capability/quota; none left → 429 when a 429/quota was seen, else 502. |
| Provider over proactive minute/day limit | Provider skipped before upstream; `/stats.provider_usage` shows usage/reset; all blocked → 429 `free_pool_exhausted` with `Retry-After`, `attempts=0`. |
| Provider quota exhausted | Provider-wide `quota_exhausted` cooldown until reset (≤7d), all models of that provider skipped across requests, other providers tried first. |
| 401/403, multi-key provider | Key index cooled; retry with another healthy key of same provider, else skip provider for this request. |
| 401/403, single-key provider | Provider-wide `key_invalid` cooldown (capped by `max_cooldown_sec`); remaining provider candidates skipped. |
| Network/timeout/first-chunk failure before write | Next candidate within failover deadline (other providers first, same provider last resort); candidate enters cooldown (`timeout`/`upstream_error`); deadline expiry → 502/429 exhaustion. |
| Failure after first stream write | Passed through; counted as `stream_breaks` unless client-canceled/write error; 2 non-client breaks in 10min cool the candidate; result is accounted and pinned. |
| Stream idle after first chunk | Closed after `stream_idle_timeout_sec` without retry; counted as `stream_breaks` with `timeout` class. |
| All pool candidates cooling | 429 `free_pool_exhausted` (or 502 if no 429 was seen) with `Retry-After`; no upstream call. |
| Capability mismatch (tools/context) | 400 before budget reserve and upstream; recorded in logs/recent requests. |
| Budget reservation denied | 402 with configured `type` and `message`. |
| Invalid reload (config/env) | 400 `config_reload_rejected`, old config stays active. |
| Client disconnect | Request context cancels upstream; reservation is released before any write, otherwise actual or estimated usage is committed. |

## Testing

- `httptest` unit/integration tests cover failover, classification and exhaustion
  paths, quota cooldown and provider skip, balanced/proactive quotas, provider
  reordering/deprioritization, capability filtering, multi-key rotation and
  all-cooling, `max_in_flight`, failover deadline, budget reserve/commit,
  sticky/body session keys and compaction lineage, round-robin/priority/balanced,
  stream timing/errors, usage fallback, unexpected cost, bad tool JSON,
  TTFT/recent stats, reload/shutdown/auth, explicit proxy routing, persistent state
  round-trips, config validation, env-file map/fresh reload, probe modes, doctor
  opencode checks, opencode-config, PID/stop/restart helper process flows and
  watcher reload.
- Manual checks: run `librewrap probe --tools --stream` and `librewrap doctor`; provider
  verification notes live in `docs/FREE_MODELS.md`.
- `go test -race` needs cgo/gcc; run in WSL or CI.

## Extension points

- New providers and free models are config-only, provided they are OpenAI-compatible.
- New providers/models and local guards are config-only. Manual probing is
  `librewrap probe`, diagnostics are `librewrap doctor`, read-only runtime metrics are
  `GET /stats`, and the budget ledger is printed by `--stats`.
