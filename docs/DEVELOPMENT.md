# Development

Developer guide for librewrap. Behavior contracts live in `docs/ARCH.md` and package
`doc.go` files; release history lives in `CHANGELOG.md`.

## Toolchain and local loop

- Go 1.27.5 (`GOTOOLCHAIN=auto`; `go.mod` requires it).
- PowerShell on Windows for a local serve; `go test -race` needs cgo/gcc and should be
  run in WSL or CI.
- No new external dependencies (stdlib plus the existing `gopkg.in/yaml.v3`).

```powershell
# Validate config and env references (no network calls).
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run

# Build the binary used by the local service.
go build -o data/librewrap.exe ./cmd/librewrap

# Run interactively (Ctrl+C / POST /admin/shutdown stops it).
go run ./cmd/librewrap --config config.yaml --env-file .env

# Install/run as detached local process; restart appends to data/librewrap.log.
.\data\librewrap.exe restart --config config.yaml --env-file .env --log-file data\librewrap.log
.\data\librewrap.exe stop --config config.yaml --env-file .env
```

`config.yaml`, `.env`, `tokens.txt` and `data/` are gitignored. Never print, copy or
commit secret values; tests must use dummy `t.Setenv` values.

## Layout

| Path | Responsibility |
|---|---|
| `cmd/librewrap/main.go` | Flag/subcommand parsing, `serve`, logger setup, dry-run/ledger output. |
| `cmd/librewrap/extras.go` | `estimate`, `quotas` (provider usage/cooldowns/named budgets from `/stats`), `savings` commands. |
| `cmd/librewrap/lifecycle.go` | PID file, health checks, `stop`/`restart`, detached spawn, fresh-`.env` loader, config watcher with debounce. |
| `cmd/librewrap/opencodecfg.go` | Builds the `providers.librewrap` JSON snippet; never embeds a real key. |
| `cmd/librewrap/opencode_init.go` | `init --opencode`: JSONC-preserving merge of `providers.librewrap` and default model, backup, atomic write. |
| `cmd/librewrap/migrate_budgets.go` | `migrate-budgets`: comment-preserving YAML conversion of legacy `budget_guard_enforced` aliases to named budgets, backup, atomic write. |
| `cmd/librewrap/route.go` | `route --file/--json`: read-only routing preview using `proxy.PreviewRoute`; `estimate --all-tiers` flags. |
| `cmd/librewrap/catalog.go` | `catalog enrich --from models.dev.json`: offline provider-feed enrichment, stdout or `--out`. |
| `cmd/librewrap/proc_*.go` | Platform-specific detached-process attributes. |
| `internal/jsonc` | Comment/trailing-comma stripping and offset-preserving JSONC parser for safe config edits. |
| `internal/keyring` | OS keyring secret resolution for `keyring:service/account` refs (Windows CredReadW, macOS `security`, Linux `secret-tool`). |
| `internal/catalog` | Offline models.dev snapshot enrichment for the dated provider feed (`docs/providers.json` v2). |
| `internal/config` | Strict YAML (`KnownFields`), `${ENV}` expansion, defaults, validation, strategies, provider guards; contract in `doc.go`. |
| `internal/netx` | Per-provider HTTP transport with explicit route (`proxy_url` → `proxy.url` → environment). |
| `internal/budget` | JSON ledger v3 (int64 1/10000 units) Guard: legacy `Reserve` → `Commit` plus named budgets and durable `pending` reservations (`named.go`) with `MarkFirstByte`, startup reconciliation, `NamedStatuses`; fsync + atomic replace; live `UpdateLimits`/`SetDayBoundary`/`SetBudgets`. |
| `internal/proxy/server.go` | `Server`, `serverState` atomic snapshot, `Reload`, `Handler` routes/auth, sticky key store, key pool, model listing. |
| `internal/proxy/handler.go` | `handleChat`, preflight errors, budget reserve (named-budget durable / legacy), token resolution, request logs. |
| `internal/proxy/route_headers.go` | Per-request `X-Librewrap-Only/Exclude-Providers` filtering and `X-Librewrap-Fallback: none` metadata; never persisted. |
| `internal/proxy/rendezvous.go` | Stateless deterministic session ordering (`sticky.mode: rendezvous`) over live candidates. |
| `internal/proxy/reconcile.go` | Periodic in-memory reservation reconciliation from durable budget pending entries. |
| `internal/proxy/ladder.go` | `handleLadderChat`: ordered tiers, `escalate_on`, min-reserve check, per-tier budget reserve, escalation headers, sticky re-stick. |
| `internal/proxy/upstream.go` | Attempt queue, failover deadline, key rotation, streaming relay, per-model stream idle timeout, `param_dialect`, `supports_stream_options`, first-byte budget marking. |
| `internal/proxy/health.go` | Candidate/provider cooldowns, reasons, `Retry-After`/quota reset parsing hooks, `/stats` cooldown views. |
| `internal/proxy/classify.go` | Failure classification, quota markers/reset parsing, capability/context filtering, lineage hashes, alias limits. |
| `internal/proxy/balance.go` | Scarcity-aware `balanced`, `latency` and catalog-price `cost` ordering, UTC-day load counters, proactive provider quotas, passive rate hints, `/stats.provider_usage`. |
| `bench/` | Reproducible fake-upstream load matrix (`healthy`/`429`/`stall`/`mid-break`) and proxy-overhead benchmarks; `BENCH_LOAD=1` gates the slow matrix. |
| `internal/proxy/state.go` | Optional atomic state snapshot (`server.state_file`): load, dirty flush, shutdown flush. |
| `internal/proxy/preview.go` | Read-only `PreviewRoute`: tier/candidate/capability/budget simulation without network or state mutation. |
| `internal/proxy/budget_warning.go` | Budget soft-warning helper (`X-Librewrap-Budget-Warning`, used-rect ratio shared with metrics/doctor). |
| `internal/proxy/stats.go` | In-memory counters, recent-requests ring, `/stats` response and access rule. |
| `internal/proxy/tooljson.go` | Post-response `bad_tool_json` validation (non-stream and SSE delta accumulator). |
| `internal/proxy/helpers.go` | Sticky fingerprints, token/cost estimates, usage extraction, candidate helpers. |
| `internal/probe` | Manual zero-cost CLI probe (`--tools`, `--stream`); skips paid models. |
| `internal/doctor` | Read-only diagnostics: config/env names, provider catalogs, local health/stats, budget, opencode checks. |
| `internal/envfile` | `KEY=VALUE` parser: `Load` (existing env wins) and `ReadMap` (fresh reload/doctor map). |

## Invariants to preserve

`docs/ARCH.md`, README and package doc comments list the full contracts. The quick checklist:

- `/v1/chat/completions` is transport-only: only `model`,
  `stream_options.include_usage` (skipped when `supports_stream_options: false`) and
  the declared per-model `param_dialect` (`max_tokens` → `max_completion_tokens`) may
  be rewritten. Never trim/summarize messages, inject DAGs/caches/classifiers or add
  hidden retries/escalation after the first client write.
- Zero-cost pools reject paid models unless the alias binds a named budget; paid
  direct aliases require `budget_guard_enforced: true` or a named budget and no
  fallback. Ladders stop at explicitly configured, budget-capped tiers; `premium` is
  `explicit_only` and validation rejects it in a ladder. Never fall back to paid
  silently.
- Named-budget reservations happen before the paid upstream call, are written to
  ledger v3 with fsync + atomic rename, fail closed on write errors, and are
  released/committed exactly once. Pending entries reconcile at startup by
  `first_byte`. `budget_exhausted` stops a ladder; `client_error` never escalates.
- Failover only before the first meaningful SSE `data:` chunk and before any client
  write; bounded by `failover_deadline_sec`. Mid-stream errors pass through.
- Config secrets are `${ENV}` references only; literal keys fail at load. Logs,
  `/stats` and the state file never contain keys, bodies or prompt text; loopback
  providers may omit `api_key`, explicit public keyless endpoints set
  `keyless: true` (mutually exclusive with `api_key`/`api_keys`), and
  non-retryable upstream error bodies are redacted (credential patterns + current
  key) before relay.
- Local tier is opt-in: loopback provider with optional `runtime:
  ollama|lmstudio|llamacpp`, zero-cost models and an explicit direct alias; doctor
  checks `/models`, probe checks tools/SSE, no automatic free-pool insertion.
- A new behavior/config/API/CLI change updates `CHANGELOG.md` under `## Unreleased`.

## Changing code

### Add a provider, model or alias

1. Add the key variable to the local `.env` (from `tokens.txt`, never into YAML).
2. Add the provider block in `config.yaml`: `base_url`, `api_key` (or `api_keys`),
   `models` with `upstream_name` and prices. Pool models must have zero prices. Set
   `context_window`, `max_output_tokens`, `supports_tools` when known; optional
   `max_in_flight`, `max_requests_per_minute`, `max_requests_per_day`, `models_url`.
3. Add pool entries with `priority` under the desired alias; `strategy: balanced` is
   the local default for free pools. Paid models need a named budget
   (`budget_guard.budgets.<name>` + `budget: <name>`) or, for a legacy direct alias,
   `type: direct` + `budget_guard_enforced: true`. Add ladders with `type: ladder`,
   ordered `tiers`, `escalate_on` and `restick_after_escalation`; never include an
   `explicit_only` alias (for example `premium`) in a ladder.
4. Verify with `--dry-run`, `librewrap doctor --json`, and
   `librewrap probe --tools --stream --json`; then sync
   `librewrap opencode-config` limits with `~/.config/opencode/opencode.jsonc`; use
`librewrap init --opencode` to merge the provider block and default model safely.
5. Record the dated verification and known limits in `docs/FREE_MODELS.md`; add a
   `CHANGELOG.md` entry.

### Add a config field

Update `internal/config/types.go` (yaml tag), `defaults.go` if it has a default,
`validate.go` (bounds/restrictions), config tests, `config.example.yaml`,
`README.md`, `README.ru.md`, `docs/ARCH.md`, `internal/config/doc.go` and
`CHANGELOG.md`. If changing it live is unsafe, reject the change in `Server.Reload`
(`server.listen`, `budget_guard.storage_path`, `budget_guard.currency`,
`server.state_file`).

### Add a failure class or quota marker

- Quota tokens live in `quotaTokens` in `internal/proxy/classify.go`; add cases to
  `internal/proxy/classify_unit_test.go`.
- Failure classes map in `failureClassForStatus`, `retryableFailureClass` and
  `reasonForFailure`. Keep the health reason, `attempt failed` log `class`,
  `/stats.cooldowns.reason` and docs aligned.
- Cooldown/provider reorder/retry ordering lives in `upstream.go` and `health.go`; add
  an `httptest` integration test in `internal/proxy` for the request path.

### Add a `/stats` field

Keep `counters` comparable (scalar fields only; existing tests compare against
`counters{}`). Record under the existing `statsTracker` mutex, expose in
`statsResponse`, cover with a `stats_test.go`/roadmap test, and update
`README.md`, `docs/ARCH.md` and `internal/proxy/doc.go`.

### Add a route, flag or subcommand

Wire it in `cmd/librewrap/main.go` or `internal/proxy/server.go`; update auth/access
rules (`/healthz` public, `/stats` and `/admin/*` loopback or bearer when
`server.api_key` is set); add CLI/endpoint tests; update README endpoint/CLI tables
and `CHANGELOG.md`.

## Testing and gate

```powershell
gofumpt -l .                                  # must print nothing; fix with gofumpt -w .
go build ./...
go vet ./...
go test ./... -count=1
go test ./internal/proxy -run TestQuotaExhaustion -count=1
wsl go test -race ./... -count=1          # or GitHub Actions ubuntu job; needs cgo/gcc
go test ./internal/... -coverprofile cover.out -count=1
go tool cover -func cover.out                 # internal target >= 80% per package
golangci-lint run ./...
gosec ./...
govulncheck ./...
go mod verify
deadcode ./...
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run
```

- Unit/integration tests use `httptest` servers and temp dirs; no real network calls
  or real secrets. `internal/proxy` helpers: `newTestProxy`, `newFlowProxy`,
  `newProviderServer`, `doChat`, `getStats`; persistence tests are in `state_test.go`;
  CLI lifecycle tests use the helper-process pattern in `cmd/librewrap/helpers_test.go`.
- Do not weaken tests, lint/security config or checks to pass; `//nolint`/`#nosec`
  requires an inline justification (existing exceptions are platform/URL checks).
- `go test -race` cannot run on this Windows host (no cgo/gcc); run it in WSL
  (`wsl.exe bash -lc "cd /mnt/e/proj/ai_wrap && go test -race ./... -count=1"`) or
  the Ubuntu job in `.github/workflows/ci.yml`. Keep `serve_watch_test.go`'s listen
  error deterministic (invalid port): Go 1.27 on Linux may allow a second bind on a
  busy port via `SO_REUSEPORT`.
- `.github/workflows/ci.yml` pins tool versions (gofumpt v0.12.0, golangci-lint
  v2.15.0, gosec v2.30.0, govulncheck v1.10.0, gitleaks v8.29.1, deadcode v0.53.0) and
  runs gofumpt, build/vet/mod verify, tests (`-race` on Ubuntu), a coverage profile
  uploaded as an artifact, lint, gosec, govulncheck, deadcode and gitleaks on push to
  `main` and pull requests.
- Benchmarks: `go test ./internal/budget -run '^$' -bench . -benchmem`.
- Fuzz seeds run in normal tests; extended fuzzing: `go test -fuzz=FuzzParseAndStrip ./internal/jsonc`, `go test -fuzz=FuzzQuotaParsing ./internal/proxy`, `go test -fuzz=FuzzNewWithLedgerBytes ./internal/budget`.
- `cover.out`, `*.exe`, `data/` and logs are local artifacts; never commit them.

## Debugging

- Structured logs are JSON lines in `data/librewrap.log` (or stderr):
  - `request completed`: `request_id` (exactly once per line), `alias`, `status`,
    `attempts`, `duration_ms`, `provider`/`model`, `route`, `ttft_ms`, tokens/cost
    when enabled, `error_code`, `stream_break`, `last_error_class`,
    `last_upstream_status`.
  - `attempt failed`: `request_id`, `alias`, `provider`, `model`, `attempt`,
    `status`, `class`, `duration_ms`, `retry_after`, `reset_delay_sec`, `error`.
  - `stream ended with error after first byte`: `request_id`, `alias`,
    `provider`, `model`, `stream_break`, `class`, `err`.
  - lifecycle/state: `config reloaded` (`changed`), `config reload skipped`
    (`no_changes`), `config reload rejected`, `state loaded`, `state file ignored`,
    `provider quota guard skipped candidate`, `provider queue wait` (`queued_wait_ms`).
- Read-only snapshots:
  `Invoke-RestMethod http://127.0.0.1:18080/stats | ConvertTo-Json -Depth 8`.
  Key blocks: `budget`, `named_budgets`, `aliases`/`providers` counters, `cooldowns`
  (`reason`, `cooling_until`), `provider_cooldowns`, `provider_usage` (including
  passive `rate_limit_remaining`/`rate_limit_reset` hints), `provider_keys`,
  `recent_requests`, `unexpected_cost`, `bad_tool_json_total`,
  `quota_exhausted_total`, `stream_breaks_total`.
- Prometheus metrics are available at `GET /metrics` (same access rule as `/stats`):
  request/token/cost/TTFT counters per alias and provider, cooldowns, key-pool
  cooling, provider quotas and global/named budgets.
- `librewrap doctor --json` checks config/env names, provider catalogs, local
  health/stats, budget, opencode.jsonc limits/default-model bypass and staleness; it
  does not call chat.
- `librewrap estimate --file request.json [--alias librewrap/auto]` estimates cost
  per tier without calling upstream; `librewrap quotas` and `librewrap savings`
  query the running server's `/stats` (provider usage, cooldowns, named budgets,
  free-tier savings at the cheapest paid model price).
- `librewrap probe --tools --stream --json` verifies real zero-cost chat/tool/SSE paths
  and skips paid models.
- `server.state_file` (`data/librewrap.state.json` locally) persists load counters,
  proactive quota windows, active candidate/provider cooldowns, key-index cooldown
  expiries and stream-break timestamps; it is readable JSON with no secrets. Delete
  it to start clean; corrupt files are ignored.

## Release checklist

1. Update `CHANGELOG.md`: move `Unreleased` entries under `## [X.Y.Z] - YYYY-MM-DD`.
2. Bump `buildVersion` in `cmd/librewrap/main.go`; update `CHANGELOG.md`, README/ARCH/FREE_MODELS and `doc.go` if behavior changed.
3. Update README/ARCH/FREE_MODELS/documentation tables and `doc.go` if behavior changed.
4. Run the full gate above; build `data/librewrap.exe`.
5. Graceful stop → replace binary → `restart`, verify `/healthz` version, `doctor`,
   `/stats` (including `named_budgets`), a zero-cost smoke request, a ladder/budget
   smoke check when changed, and (when needed) state persistence across restart.
   Note restart-only config changes: `server.listen`, `budget_guard.storage_path`,
   `budget_guard.currency`, `server.state_file`.
6. Commit with Conventional Commits, push `main` and confirm the CI workflow
   (Ubuntu `-race` + Windows + security scans) is green.

## Known limitations

- Local proactive request guards are conservative estimates in fixed UTC windows, not
  provider quota accounting; remaining quota is learned from upstream 429/reset data.
- Sticky pins and lineage hashes stay in memory (reset on restart); `state_file`
  restores candidate/provider cooldowns, key-index cooldown expiries, load counters
  and quota windows only.
- Legacy `budget_guard_enforced: true` aliases without a named budget use the
  in-memory global reservation (not crash-durable); `doctor` warns and
  `migrate-budgets` converts them to durable named budgets with a config backup.
- Upstream billing 402 errors classify as `billing_blocked` (separate from
  `key_invalid` and free-tier `quota_exhausted`); cooldown is capped by
  `max_cooldown_sec` and shown in `/stats`, `/metrics` and `doctor`.
- `doctor` checks `/models` reachability, not chat quota; use `probe` for chat.
- `go test -race` is not available on this Windows host without gcc; use WSL or CI.
