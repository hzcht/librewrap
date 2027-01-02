# Changelog

Notable changes to librewrap. Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
versions track `buildVersion` in `cmd/librewrap/main.go`.

## [0.11.2] - 2027-01-02

### Added

- Explicit `keyless: true` provider option for public OpenAI-compatible endpoints
  that issue no API key; it omits `Authorization`, is mutually exclusive with
  `api_key`/`api_keys` and is required for non-loopback keyless providers.
- `docs/FREE_MODELS.md` records the 2027-01-02 `tokens.txt` provider scan:
  `dlnew`, keyless `ovhkepler` and free-key `flopmesh` added to free pools;
  non-routed paid/unavailable providers and the second redmadrouter key are
  documented.

## [0.11.1] - 2027-01-02

### Fixed

- Streaming failover now caps response-header wait and remaining first-token
  wait by the shared `failover_deadline_sec` budget (including queue wait time),
  so a stalled stream candidate cannot push an attempt past the pre-first-token
  deadline; explicit `max_ttft_sec` remains an unclipped override.

## [0.11.0] - 2027-01-02

### Added

- Per-request routing headers: `X-Librewrap-Only-Providers`,
  `X-Librewrap-Exclude-Providers` and `X-Librewrap-Fallback: none` (one
  candidate/tier, no pool failover or ladder escalation; excluding a pinned
  provider re-pins on success).
- Per-key daily usage in `/stats.key_usage`: attempts, requests, errors, tokens
  and cost keyed by provider key index (key values/hashes are never exposed).
- Release workflow now attests build provenance for zip archives and
  `checksums.txt` (`actions/attest-build-provenance`, `id-token`/`attestations`
  permissions); SECURITY.md documents `gh attestation verify`.
- Dated, sourced machine-readable free-provider feed at `docs/providers.json`
  and roadmap/task plan with verification commands at `docs/TASKS.yaml`.
- Named budgets now support `on_cap: block | downgrade | warn`:
  `downgrade` with `downgrade_to` re-dispatches a cap-exhausted request to a
  cheaper, non-`explicit_only` alias (validated for target existence, downward
  price, and cycles) and marks it with `X-Librewrap-Downgraded-From/To`; `warn`
  allows the request past the cap with `X-Warning` and
  `X-Librewrap-Budget-Warning`. Default remains fail-closed `block`.

### Changed

- Budget ledger schema v3 stores all amounts as int64 units of 1/10000 currency
  (no float64 drift); existing v2 ledgers are converted and rewritten atomically
  on first load.
- Cost-optimized pool strategy (`strategy: cost`): catalog input price, then
  output price, unknown prices last, with balanced-style headroom/load tie-breaks.
- Pool cooldown defaults are differentiated by failure class (429 15s, 5xx 60s,
  network/timeout 90s), still double per consecutive failure and cap at
  `max_cooldown_sec`; `pool_health.jitter` (default 0.2) applies downward jitter
  to computed cooldowns. Retry-After is not jittered.
- Preflight input-token estimate uses the LLM0 message-framing formula
  `sum(len(role) + len(content) + 4) / 4` with raw-body fallback.
- v0.11 routing: `strategy: p2c` (power of two choices by observed
  success/TTFT), `strategy: headroom` (leftover quota × (1 - in-flight)), and
  opt-in stateless `sticky.mode: rendezvous` (deterministic session hash over
  live candidates, no stored pins).
- First-token timeout resets on reasoning-only SSE deltas so thinking models are
  not cut off before their first content/tool token.
- Periodic budget reconciliation rebuilds in-memory reservations from durable
  pending entries and logs drift (in addition to startup crash reconciliation).
- Named-budget 402 responses now include `Retry-After` until the binding
  day/month rollover, `X-Librewrap-Next-Reset`, and spent/cap details.
- Request logs/events decompose usage into `fresh_prompt_tokens` and
  `cached_prompt_tokens` (cached is a subset of prompt tokens); `/stats` and
  `/metrics` expose `policy_blocked_total` (budget denials separate from
  upstream failures), `cancelled_cost_total`, and fresh prompt token counters.
- OS keyring secret references: `api_key`/`api_keys` accept
  `keyring:service/account` resolved via Windows Credential Manager (`CredReadW`),
  macOS Keychain (`security`) or Linux `secret-tool`; `${ENV}`/`.env` remain
  supported and `doctor` warns if the keyring backend is unavailable.
- Offline models.dev enrichment (`librewrap catalog enrich --from ...`) and
  provider feed schema v2 (`librewrap.providers.v2`) with models.dev-aligned
  `limit`, `cost`, `capabilities` and `modalities` metadata.
- Optional `cost_per_1m_cached_input` model price for cached prompt tokens;
  `actualCost` splits cached/fresh input when provider cost is not trusted.
- `doctor` reports local-tier providers as an available 0-cost floor (or warns
  when a local runtime is configured but not referenced by any alias).
- Quota cooldowns without a reset hint now double from `max_cooldown_sec` up to
  the 7-day cap on repeated failures (reset-canary probing); `route`/`estimate`
  tier previews expose `cold_prefix_penalty` when cached-input pricing is set.
- Added `examples/` client recipes for OpenCode, Aider, Continue/Cursor, milk,
  local Ollama, the honest Claude Code limitation and a Grafana dashboard JSON.
- Added `strategy: reset-aware` (quota-reset-aware tie-breaking) and
  `librewrap eval --file prompts.jsonl --aliases ...` side-by-side replay with
  tokens/cache/cost/TTFT/duration per alias.
- Added reflection tests enforcing that persisted ledger/state/recent-request
  schemas contain no body-capable fields, and `bench/` with a fake-upstream load
  matrix and proxy-overhead benchmarks.
- Upstream 413 responses for request size / per-minute or per-day token limits
  (`Request too large ... tokens per minute (TPM)`) are classified as
  capability failures so the pool fails over to the next candidate instead of
  relaying the provider error immediately.

## [0.9.3] - 2027-01-01

### Added

- Passive `bad_tool_delta` detection for streamed tool-call deltas that omit
  `id` or `function.name` on first appearance; counted per alias/provider and
  globally in `/stats` and `/metrics` (`librewrap_bad_tool_delta_total`) with a
  structured warning log, without modifying or delaying the relayed stream.
- Codecov upload step in CI for `coverage.out` (Ubuntu job, non-blocking on
  external upload failure).

### Fixed

- Restored `go 1.27.5` directive in `go.mod`; Go 1.26.1 with toolchain 1.27.5
  broke `govulncheck` on Go 1.27.5 standard library sources.
- Restored green CI on Linux and Windows; release v0.9.2 goreleaser remained green.

## [0.9.2] - 2026-12-30

### Added

- Stream-break observability: `librewrap_stream_breaks_total{cause=...}` splits
  `client_cancel`, `upstream_eof`, `upstream_reset`, `idle_timeout`, `write_error`
  and `other`; `librewrap_provider_client_cancel_ratio{provider}` exposes
  client-stop rates per provider; `/stats` includes `stream_breaks_by_cause`,
  `client_cancels_total` and per-provider/alias `client_cancels`.
- `librewrap_provider_top1_share` gauge and `/stats.provider_top1_share`
  measure concentration on the busiest provider.
- Cached prompt token counters (`*_cached_prompt_tokens_total`), parsing
  OpenAI `prompt_tokens_details.cached_tokens` and `cache_read_input_tokens`.
- Sticky-source counters (`librewrap_sticky_source_total{source=...}`,
  `/stats.sticky_source_counts`).
- Config reload metrics (`librewrap_config_reloads_total{result=...}`) and
  `/stats.config_reloads` + `last_reload{last_at,last_error}`; rejected reloads
  record the reason.
- Optional `logging.events_file` JSONL event log teed alongside normal logs.
- Optional per-alias/pool-entry `max_ttft_sec` first-token deadline override and
  the `latency` pool strategy (orders candidates by observed provider TTFT,
  unknown providers keep config order after measured ones).
- `librewrap drill [--tier cheap|local|all]`: in-process loopback drill of the
  paid reserve -> commit path and keyless local tier without touching production
  ledger/config.
- `doctor` reports cold pool reserves (`cold_reserve: ... has 0 requests since
  server start`).

### Changed

- `librewrap_stream_breaks_total` is now labeled by `cause`; the previous
  unlabeled real-break total remains as `librewrap_stream_breaks_real_total`.
- Field report and README statistics updated from the full 27-30 December log
  (1319 completed requests, 98.0% success, 39 failover rescues, 142.2M prompt
  tokens, 0.069 RUB spend).
- Added root package documentation (`doc.go`) and README pkg.go.dev/Codecov
  badges.

## [0.9.1] - 2026-12-30

### Added

- macOS release builds (`darwin/amd64`, `darwin/arm64`) alongside Windows and
  Linux archives.
- Checksum-verified binary installers: `install.ps1` (Windows) and `install.sh`
  (Linux/macOS) download the latest release, verify `checksums.txt` and install
  `librewrap`.
- `presets/minimal.yaml`: one-key OpenRouter free-only preset used by the
  two-minute quickstart.
- Field report with measured traffic, cost and latency:
  `docs/FIELD_REPORT_2026-12.md`, summarized in README/README.ru.

### Changed

- Go module path is now `github.com/hzcht/librewrap`, so
  `go install github.com/hzcht/librewrap/cmd/librewrap@latest` works and
  pkg.go.dev can index the module.
- README budget-ladder costs use measured agent traffic (~120k input / ~930
  output tokens per call): cheap ~0.43 RUB/call, 30 RUB/day ≈ 3.5 heavy sessions.
- README/README.ru quickstart starts with prebuilt installers and the minimal
  preset instead of cloning and editing the full config.

## [0.9.0] - 2026-12-30

### Added

- Release workflow (`.github/workflows/release.yml`, `.goreleaser.yaml`) for
  Windows/Linux/macOS binaries and `checksums.txt`; README badges and a comparison
  table, `SECURITY.md`, `CONTRIBUTING.md`, issue templates and a GitHub metadata
  launch checklist (`docs/launch/GITHUB_METADATA.md`).
- `GET /metrics` Prometheus text endpoint: build/uptime info, alias and provider
  request/error/attempt/token/cost/TTFT counters, provider key pools, active
  candidate/provider cooldowns, proactive provider quotas, and global/named budget
  spend/reserved/limits. Same loopback-or-bearer access rule as `/stats`.
- `server.state_file` now also persists key-index cooldown expiries (provider, index
  and until only; never key values or hashes), so multi-key providers keep skipping
  a cooled key across restart.
- `librewrap init --opencode [--opencode-path path] [--dry-run]`: merges
  `providers.librewrap` and a librewrap default model into JSONC OpenCode config
  while preserving comments/unrelated keys, creates a timestamped backup on change,
  is idempotent, and never embeds config secrets. Adds offset-preserving
  `internal/jsonc` parser shared with `doctor` comment stripping.
- Billing-block classification: upstream 402 `insufficient_credits`/balance errors
  now open provider/candidate cooldown reason `billing_blocked` (distinct from
  `key_invalid` and free-tier `quota_exhausted`), surfaced in `/stats`, `/metrics`
  and `doctor` warnings.
- `librewrap migrate-budgets [--dry-run]`: converts legacy aliases using
  `budget_guard_enforced` without a named budget into durable named budgets while
  preserving YAML comments/formatting, with timestamped backup and atomic write;
  `doctor` warns about unmigrated legacy aliases.
- `librewrap route --file request.json [--json]` and `estimate --all-tiers`:
  read-only routing preview (sticky source, ladder tiers, live candidates,
  capability/context gaps, budget reserve check) without upstream calls or state
  mutation.
- Budget soft-landing: `budget_guard.warn_at` (default 0.8, 0 disables) adds
  `X-Librewrap-Budget-Warning`, `*_used_ratio`/`*_warning` gauges in `/metrics`,
  `doctor` warnings and `WARN` in `quotas`; advisory only (never denies requests).
- Fuzz targets for JSONC parse/strip, quota/reset parsers and ledger loading
  (seed corpus runs in regular `go test`).
- Local tier support: loopback providers (`127.0.0.1`/`::1`/`localhost`) may omit
  `api_key`; optional `runtime: ollama|lmstudio|llamacpp` (requires loopback
  `base_url`); probe/doctor omit empty Authorization headers; docs/config example
  show an explicit `librewrap/local` direct alias.
- Upstream non-retryable error bodies are redacted (Authorization/Bearer/sk-,
  api_key/secret fields and current provider key) before relay; success bodies are
  never rewritten.

### Fixed

- CI pins gitleaks `v8.29.1` (legacy module path
  `github.com/zricethezav/gitleaks/v8`); `v8.30.1` fails `go install` with a
  module checksum mismatch against `sum.golang.org`.
- `.gitattributes` forces LF line endings for Go and text files so `gofumpt -l .`
  does not fail on the Windows CI runner after CRLF checkout.

### Changed

- Ledger v2 writes compact JSON (same schema) instead of indented JSON, reducing
  reservation/commit write size.
- CI runs `deadcode ./...` and uploads Linux coverage artifacts; `internal/budget`
  has expanded edge-case tests (95% statement coverage) and benchmarks.
- Startup pending reconciliation drops a redundant change-tracking branch.

## [0.8.0] - 2026-12-29

### Added

- Named budgets: `budget_guard.budgets.<name>` with `daily_limit`,
  `monthly_limit`, `hard_stop` and `day_boundary` (`local`/`utc`); aliases bind
  one via `budget: <name>`. Ledger v2 stores per-budget day/month spend and
  durable `pending` reservations (fsync + atomic rename, fail-closed on write
  error) with startup reconciliation (`first_byte` commits the estimate, other
  pending entries are released).
- Ladder aliases (`type: ladder`): ordered `tiers`, `escalate_on` (default
  `pool_exhausted`, `candidates_exhausted`, `capability_gap`, `context_gap`),
  `escalation_min_reserve_sec` deadline guard and `restick_after_escalation`;
  pre-first-byte escalation only; `premium` stays `explicit_only`; client errors
  never escalate; budget denial returns 402 `budget_exhausted` and stops.
- `librewrap/cheap` paid flash pool (`qwen3.7-flash`, `deepseek-flash`) under the
  `cheap` budget (30 RUB/day, 600 RUB/month) and `librewrap/auto` ladder
  (`free → cheap`) in `config.example.yaml` and local config.
- `/stats.named_budgets` with live spend/limits/reservations for each named budget;
  `librewrap quotas` prints them from the running server.
- Per-model `stream_idle_timeout_sec`, `supports_stream_options` and opt-in
  `param_dialect` (`max_tokens` → `max_completion_tokens`).
- Structured response headers: `X-Librewrap-Tier`, `X-Librewrap-Escalated`,
  `X-Librewrap-Escalation-Reason`, `X-Librewrap-Next-Reset`,
  `X-Librewrap-Budget-Remaining`.
- CLI: `estimate --file request.json [--alias name]`, `quotas`, `savings`,
  `serve` alias; `doctor` warns when the OpenCode default model bypasses
  librewrap.
- Scarcity-aware `balanced` ordering by remaining quota fraction; passive
  `X-RateLimit-Remaining/Reset` hints on successful responses in
  `/stats.provider_usage`.
- GitHub Actions CI (ubuntu `-race`, windows build, gofumpt, vet, test,
  golangci-lint, gosec, govulncheck, gitleaks).

### Changed

- Paid models may appear in a pool only when the alias binds a named budget;
  zero-cost pools without a budget still reject paid entries.
- `config.example.yaml`, README (English/Russian) repositioned around continuity
  and budget control; README diagrams updated for the ladder and named budgets.

## [0.7.0] - 2026-12-29

### Added

- Developer documentation: `docs/DEVELOPMENT.md` with local workflow, package map,
  testing/gate, debugging, extension guides and release checklist.

### Changed

- Project renamed from **ai_wrap** to **librewrap**: Go module, binary/CLI, health
  service identity, response headers (`X-Librewrap-*`), environment variable
  `LIBREWRAP_API_KEY`, local guard/message wording, default PID/log/state file names,
  aliases (`librewrap/free`, `librewrap/premium`, ...), tests, docs and OpenCode
  provider/model references.
- OpenCode config now uses provider `librewrap` and `librewrap/<model>` model IDs;
  `librewrap opencode-config` and `doctor` emit/check that provider key.
- Documentation audit: `docs/FREE_MODELS.md` is now a concise, dated verification
  snapshot instead of an append-only diary; README, `docs/ARCH.md` and package doc
  comments were aligned with current behavior.
- README rewritten as a concise bilingual guide (English `README.md`, Russian
  `README.ru.md`) with Mermaid request-flow and failover diagrams.
- `.gitignore` hardened against secret leaks: `tokens.txt`, `config.yaml`, `.env`,
  `.env.*` (except `.env.example`), `*.key`, `secrets/` and `data/` stay untracked;
  config still rejects literal API keys.

## [0.6.0] - 2026-12-28

### Added

- Optional `server.state_file` persistent operational snapshot: balanced UTC-day load
  counters, proactive quota windows, active candidate/provider cooldowns and active
  stream-break timestamps.
- Startup restore in `proxy.New` (`state loaded` log; missing, corrupt or unsupported
  files are ignored with a warning; expired entries are dropped).
- 30-second dirty-flush loop in `serve` plus final flush on shutdown; atomic
  temp-file + rename write with `0600` permissions.
- `FlushState()` and `StartStatePersistence()` proxy APIs for embedding and tests.

### Changed

- `/admin/reload` rejects `server.state_file` changes without restart; hot reload
  continues to preserve in-memory state.
- Local config enables `./data/librewrap.state.json`; `config.example.yaml`, README
  and ARCH.md document the state file and its exclusions.

### Security

- State snapshots never contain API keys, request bodies/prompts, sticky pins or
  lineage hashes; the local config backup containing a literal key remains removed.

## [0.5.0] - 2026-12-28

### Added

- `balanced` pool strategy: within priority tiers chooses the provider with the fewest
  UTC-day attempts, then the model with the fewest attempts; sticky pins stay first;
  load increments on every upstream attempt.
- Proactive provider guards `max_requests_per_minute` and `max_requests_per_day`
  with fixed UTC windows, selection filtering, concurrent-attempt check, and
  `/stats.provider_usage` (limits, usage, reset countdowns).
- Quota markers for `insufficient balance` / `insufficient_balance`, `quota_exhausted`,
  `free_quota_exhausted`, `add credits`, `credit(s) insufficient`, `add a card`,
  `billing_no_api_budget`, `payment/subscription required`.

### Changed

- 5xx, transport errors and timeouts now try other providers before remaining models
  of the failing provider, like 429/401/403/quota; those failures also trigger the
  30-second provider soft de-prioritization.
- Local config uses `balanced` for free pools, `max_in_flight: 4` for pooled free
  providers and conservative guards (openrouter 50/day, heli 10/min + 100/day,
  neuralgate 5/day, iri 5/day, requesty 20/min + 200/day, tokenrouter 5/min,
  zveno 6/min).

## [0.4.0] - 2026-12-28

### Added

- Structured logs: `attempt failed` events (`provider`, `model`, `status`, `class`,
  `duration_ms`, `retry_after`, `reset_delay_sec`), `last_error_class` and
  `last_upstream_status` on failed `request completed`, request/alias/provider/model
  on stream warnings, JSON-only lifecycle logs.
- Provider-wide `quota_exhausted` cooldown (until reset, max 7 days) and `key_invalid`
  cooldown; reason taxonomy (`quota_exhausted`, `rate_limited`, `timeout`,
  `capability`, `upstream_error`, `key_invalid`); `cooling_until` and
  `provider_cooldowns` in `/stats`; stale reasons clear on expiry.
- `server.stream_idle_timeout_sec` (default 90): aborts idle SSE streams after the
  first chunk without retry; non-client stream breaks increment `stream_breaks` and two
  breaks within 10 minutes cool the candidate.
- `doctor`: checks `~/.config/opencode/opencode.jsonc` `providers.librewrap` base URL,
  aliases and context/output limits, warns about models missing metadata, skips
  `go run` temp binaries in staleness checks.
- `watch_config`: 1s polling, ~500 ms stability debounce, no-op reload skip
  (`config reload skipped`, `no_changes`) and changed top-level sections logging.
- Optional provider `models_url` override for `doctor` catalog checks.
- Local config integration: additional free providers (Groq, OrcaRouter, TokenRouter,
  byNara, Zveno, Google AI, Kilo, Heli, NeuralGate, IRI, AetherComputee, Requesty),
  catalog-only Cohere, and paid direct aliases DeepSeek/OpenAI; docs and
  `opencode-config` output updated.

### Fixed

- Duplicate `request_id` key in structured log lines.
- Extension of `/v1/models` limits via alias overrides or minimum positive model
  metadata (with conservative metadata filled for providers that omit it).
- Shutdown timeout no longer emits plain-text lines outside the JSON log.
- Removed the redundant backup copy containing a literal provider key.

## [0.3.0] - 2026-12-28

### Added

- First full release: local OpenAI-compatible proxy with `/healthz`, `/v1/models`,
  `/v1/chat/completions`, `/stats`, `/admin/reload`, `/admin/shutdown`.
- Transport-only request path: raw JSON pass-through, rewriting only `model` and
  `stream_options.include_usage`; pools are zero-cost only; direct paid aliases
  require `budget_guard_enforced: true`.
- Strict YAML config with `${ENV}` references only (literal keys rejected),
  injectable lookup for fresh-`.env` reload, `.env` loader (`Load`, `ReadMap`), and
  explicit per-provider HTTP proxy routing (`proxy.url`, `proxy_url`, `direct`, env).
- Persistent Budget Guard ledger with synchronous `Reserve`/`Commit`, daily/monthly
  caps, currency check, atomic replace, and live `UpdateLimits`.
- Sticky sessions (header → body session fields → fingerprint with compaction lineage
  → client hash), round-robin/priority selection, pre-first-byte failover and
  `failover_deadline_sec`.
- Failure classification (401/403 provider skip, capability 4xx retry, quota detection
  and reset parsing, long quota cooldown), provider reordering and soft
  de-prioritization, multi-key rotation with per-key cooldown, `max_in_flight`.
- Capability filter for tools/context, `unexpected_cost` detection, `bad_tool_json`
  detector, SSE relay with first-token timeout, usage sniffing and delta fallback.
- `X-Request-ID`, `X-Librewrap-Provider/Model/Attempts/Cost/TTFT-Ms` headers; `/stats`
  with alias/provider counters, cooldowns, recent-requests ring, TTFT and key pool
  summaries.
- CLI: `probe [--tools] [--stream] [--json]`, `doctor [--json]`, `opencode-config`,
  `stop`/`restart`, PID file, `watch_config` hot reload, `--dry-run`, `--stats`.
