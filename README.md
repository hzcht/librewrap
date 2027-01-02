# librewrap

**Free tiers run out mid-session. librewrap keeps the session alive.**

**English** | [Русский](README.ru.md)

[![CI](https://github.com/hzcht/librewrap/actions/workflows/ci.yml/badge.svg)](https://github.com/hzcht/librewrap/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/hzcht/librewrap.svg)](https://pkg.go.dev/github.com/hzcht/librewrap)
[![Coverage](https://codecov.io/gh/hzcht/librewrap/branch/main/graph/badge.svg)](https://app.codecov.io/gh/hzcht/librewrap)
[![License: MIT](https://img.shields.io/github/license/hzcht/librewrap)](LICENSE)
[![Go version](https://img.shields.io/github/go-mod/go-version/hzcht/librewrap)](go.mod)
[![Latest release](https://img.shields.io/github/v/release/hzcht/librewrap)](https://github.com/hzcht/librewrap/releases)

A local OpenAI-compatible gateway for OpenCode and any OpenAI client, shipped as
one Go binary. It routes across free pools, fails over before the first byte,
escalates explicitly to a capped cheap tier, and never spends money silently.

```mermaid
flowchart LR
    C[OpenCode / client] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> R{Alias type}
    R -->|pool| P[Free pool selection<br/>sticky → capability → context → quotas → strategy]
    P --> U[Upstream attempt]
    U -->|2xx / first SSE chunk| OK[Relay response<br/>usage, TTFT, sticky pin]
    U -->|failure before first byte| F{Retry?}
    F -->|yes| P
    F -->|no| E[Relay error or escalate]
    R -->|ladder| L{free → cheap<br/>never premium}
    L --> P
    L -->|pool exhausted / gap| B[Budget Guard reserve<br/>named budget, durable pending]
    B --> CH[Cheap paid tier]
    R -->|direct paid| B2[Budget Guard reserve] --> PR[Premium provider]
    LW <--> ST[(optional state file)]
```

```mermaid
sequenceDiagram
    participant C as Client
    participant W as librewrap
    participant A as Candidate A
    participant B as Candidate B
    C->>W: POST /v1/chat/completions
    W->>A: attempt within failover_deadline_sec
    A-->>W: 429 quota / 5xx / timeout
    Note over W: candidate cooldown
    Note over W: provider-wide cooldown for quota or 401/403
    Note over W: other providers tried first
    W->>B: next candidate
    B-->>W: 200 + first SSE data chunk
    W-->>C: stream relay
    Note over W,C: no failover or escalation after first byte
```

## What it is — and what it is not

| It is | It is not |
|---|---|
| An airbag for rate limits: pre-first-byte failover across pools | A free-AI-forever aggregator; free tiers are 5–50 req/day |
| A budget controller: named budgets, reserve → commit ledger, hard caps | An orchestrator: no DAG, decomposition or prompt rewriting |
| One local endpoint for all aliases and clients | A cloud proxy; keys and prompts stay on your machine |

Trust boundary: **official API keys only** — no subscription/OAuth routing, no
shared keys and no relay backends. The three things free-only routers lack: a
durable budget ledger, an explicit paid ladder, and OpenCode-native setup.

## How it compares

| Project | Shape | Free-tier failover | Paid budget ladder | OpenCode setup | Notes |
|---|---|---|---|---|---|
| **librewrap** | local Go binary | yes, pre-first-byte | yes, named budgets + explicit premium | `init --opencode` | transport-only, RU/CIS providers, sticky sessions |
| [free-llm-proxy-router](https://github.com/kaiser-data/free-llm-proxy-router) | local Go binary | yes | no, free-only | generic OpenAI endpoint | auto-discovery, prebuilt binaries, large free catalog |
| [LiteLLM](https://github.com/BerriAI/litellm) | Python gateway | provider-dependent | budgets/virtual keys | generic OpenAI endpoint | broad provider coverage, heavier footprint |
| [new-api](https://github.com/QuantumNous/new-api) | self-hosted web gateway | provider-dependent | quotas/credits | generic OpenAI endpoint | web UI and multi-user management |
| [OpenRouter](https://openrouter.ai) | hosted API | hosted free models | credits | generic OpenAI endpoint | cloud service, not local |

## Budget ladder

Free is the airbag. Flash-class is the workhorse. Pro is the scalpel.

| Tier | Example | Approx. cost per call* | 20-call session | Role |
|---|---|---|---|---|
| `librewrap/free` | pooled free tiers | 0 ₽ (5–50 req/day/provider) | breaks when quota dies | airbag |
| `librewrap/cheap` | qwen3.7-flash | ~0.43 ₽ | ~8.6 ₽ | daily driver |
| `librewrap/premium` | deepseek-v4-pro | ~18.7 ₽ | ~373 ₽ | synthesis, hard debugging |

\* measured from real traffic: ~120k input / ~930 output tokens per call,
RedMadRouter prices from `config.example.yaml`. Agent traffic is input-heavy
(88:1 input:output in the field report), so input price dominates the tier cost.

`librewrap/auto` is a ladder: free pool first, then `cheap` under its own daily
cap (`budgets.cheap.daily_limit`, default 30 ₽ ≈ 3.5 heavy sessions). `premium` is
`explicit_only: true` and can never be reached silently. When every tier is
exhausted the response is an honest 429 with `Retry-After`/`X-Librewrap-Next-Reset`
when a reset time is known; a tier whose budget cap is reached stops the ladder
with 402 `budget_exhausted`.

## Field report - 6 days of real OpenCode traffic (Dec 27, 2026 - Jan 2, 2027)

2,444 completed requests through the proxy, 21 providers configured, 13
carrying load. The first three days were almost free (98.0%, 0.016 RUB); after
the free pools ran dry, the explicit cheap ladder took over.

| Metric | Value |
|---|---|
| Success rate | **97.8%** (2,390 × 200) |
| Rescued by pre-first-byte failover | **65 requests** (up to 14 attempts) |
| Prompt tokens served on free tiers | **253.7M** (~110.7k per request, 178.5:1 input:output) |
| Paid cheap escalation | 160 requests, 11.0M prompt + 67k completion tokens |
| Actual spend | **47.70 RUB** (0.016 RUB first 3 days + 47.68 RUB in v0.9.3; log sum exact) · unexpected_cost: 0 · silent paid fallback: 0 |
| Equivalent spend at deepseek-v4-flash pricing | ~9,330 RUB |
| Equivalent spend at deepseek-v4-pro pricing | ~41,500 RUB |
| Real upstream stream breaks (after first byte) | **12 / 2,444 = 0.5%** (0 in v0.9.3 process) |
| Client-initiated cancellations | 330 in the log; 74 in v0.9.3 (normal OpenCode stop behavior, not failures) |
| Broken tool-call JSON / delta | 1 historic; **0 / 0** in v0.9.3 |
| TTFT p50 / p95 | 1.43s / 5.53s (v0.9.3: 1.30s / 8.61s) |

The v0.9.3 process (20.9 h, 311 requests, 284 × 200 = 91.3%) shows the new
reality: free pools mostly exhausted (`kilo` 0/8, `tokenharbor` 0/19, `anyapi`
0/14, `openrouter` 0/6), so `redmadrouter/qwen3.7-flash` carried 159 successes
(56.0%) for 47.68 RUB with 18 × 429, 5 × 502 and 4 × 402 `budget_exhausted`
from the 30 RUB cheap daily cap. Budget Guard stayed fail-closed (0
unexpected cost, 4 reservation-based 402s before actual cap), 20.9M prompt
tokens (83.2%) were cache hits, and 74 client cancels were normal OpenCode
stops against 0 real stream breaks. Conclusion: free-tier capacity is now the
limiting factor; warm reserves and an explicit capped cheap ladder matter more
than extra retry logic.

*Numbers from structured JSON logs and live `/stats`/`/metrics`; no prompts or
keys were logged. Details:
[`docs/FIELD_REPORT_2027-01.md`](docs/FIELD_REPORT_2027-01.md) (cumulative) and
[`docs/FIELD_REPORT_2026-12.md`](docs/FIELD_REPORT_2026-12.md) (first 3 days).*

## Releases

Tagged builds are published on the [Releases](https://github.com/hzcht/librewrap/releases) page:

- Windows: x64 (`amd64`), x32 (`386`), ARM64
- Linux: x64 (`amd64`), x32 (`386`), ARM64, ARMv6, ARMv7
- macOS: x64 (`amd64`), ARM64

Each release includes `checksums.txt`.

## Quick start

Install the latest binary (checksum-verified):

Windows PowerShell:

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/hzcht/librewrap/main/install.ps1 -OutFile install.ps1
.\install.ps1
```

Linux/macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/hzcht/librewrap/main/install.sh | sh
```

Open a new terminal after installation, or run the printed path directly.

### First request in under two minutes

```powershell
$env:OPENROUTER_API_KEY="..."          # PowerShell
# export OPENROUTER_API_KEY="..."       # bash
Copy-Item presets/minimal.yaml config.yaml
librewrap --config config.yaml --dry-run
librewrap --config config.yaml
librewrap init --opencode
```

`presets/minimal.yaml` is a one-key free-only OpenRouter setup; its `librewrap/auto`
alias is a free pool. For the full provider list use `config.example.yaml`.
Select `librewrap/auto` in OpenCode, or point any OpenAI client at
`http://127.0.0.1:8080/v1`.

From source:

```powershell
go install github.com/hzcht/librewrap/cmd/librewrap@latest
```

| Command | Purpose |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Check zero-cost models; paid models are skipped |
| `librewrap doctor [--json]` | Read-only checks: config, providers, budget, OpenCode, default-model bypass |
| `librewrap opencode-config` | Print the `providers.librewrap` block for `opencode.jsonc` |
| `librewrap init --opencode [--opencode-path path] [--dry-run]` | Merge `providers.librewrap` and a librewrap default model into `opencode.jsonc` (preserves comments, creates backup) |
| `librewrap migrate-budgets [--dry-run]` | Convert legacy `budget_guard_enforced` aliases (without named budgets) to durable named budgets; creates config backup |
| `librewrap estimate --file request.json [--alias librewrap/auto] [--all-tiers]` | Estimate cost per alias/tier without calling upstream; `--all-tiers` shows every alias and ladder tier |
| `librewrap route --file request.json [--json]` | Read-only routing preview: sticky source, tiers, live candidates, capability gaps, budget check and `cold_prefix_penalty` without upstream calls |
| `librewrap quotas` | Show provider quota windows, cooldowns and named budgets from `/stats` (marks budgets at `warn_at` with `WARN`) |
| `librewrap savings` | Estimate saved money from free-tier tokens |
| `librewrap drill [--tier cheap|local|all]` | In-process loopback drill of paid reserve→commit and the keyless local tier; never touches production config or ledger |
| `librewrap catalog enrich --from models.dev.json [--feed docs/providers.json] [--out path]` | Offline enrich the dated provider feed with context/capabilities/pricing metadata from a local models.dev snapshot; no network |
| `librewrap eval --file prompts.jsonl [--aliases a,b] [--base-url url] [--out report.json]` | Replay fixed prompts across aliases and report tokens, cache hits, cost, TTFT p50/p95 and duration per alias (milk-style eval) |
| `librewrap stop` / `restart` | Graceful stop or detached restart via PID file |

## OpenCode setup

Run `librewrap init --opencode` to merge `providers.librewrap` into
`~/.config/opencode/opencode.jsonc` (or `--opencode-path`), preserving comments
and unrelated keys; it updates a bypassing default model to a librewrap alias
(preferring `librewrap/auto`), creates a timestamped backup on change, and
supports `--dry-run`. `librewrap opencode-config` still prints the provider block
for manual setup. `doctor` warns if the default model bypasses librewrap and
Budget Guard. Restart OpenCode after config changes; running processes cache the
old provider list. Do not reuse one static `X-Session-ID` value across sessions:
pinning uses `sticky.header`, body fields or a conversation fingerprint.

## Local tier (optional)

A loopback OpenAI-compatible runtime is a zero-cost local tier. It is opt-in:
wire it as a provider and an explicit direct alias (`librewrap/local`), then use
it directly or as a tier in a ladder. Loopback providers (`127.0.0.1`, `::1`,
`localhost`) may omit `api_key`; `runtime` accepts `ollama`, `lmstudio` or
`llamacpp` and requires a loopback `base_url`.

```yaml
providers:
  ollama:
    base_url: "http://127.0.0.1:11434/v1"
    runtime: "ollama"
    models:
      qwen2.5-coder:7b:
        upstream_name: "qwen2.5-coder:7b"
        cost_per_1m_input: 0.0
        cost_per_1m_output: 0.0
        context_window: 32768
        max_output_tokens: 8192
        supports_tools: true
aliases:
  librewrap/local:
    type: "direct"
    provider: "ollama"
    model: "qwen2.5-coder:7b"
    budget_guard_enforced: false
    fallback_policy:
      enabled: false
```

For LM Studio use `base_url: "http://127.0.0.1:1234/v1"` and `runtime: "lmstudio"`.
`doctor` checks the runtime's `/models` reachability; `probe` verifies tools/SSE
against the local model. Tool calling and context limits depend on the pulled
model. The local alias is never added to a free pool automatically.

## Behavior

- **Transport-only.** Only `model` and `stream_options.include_usage` are
  rewritten, plus opt-in per-model `param_dialect` (`max_tokens` →
  `max_completion_tokens`) and per-model `supports_stream_options: false`.
  Prompts are never edited, trimmed or cached.
- **Named budgets.** `budget_guard.budgets.<name>` defines independent
  `daily_limit`/`monthly_limit` caps, `hard_stop` and `day_boundary` (`local` or
  `utc`); aliases bind one via `budget: <name>`. Named-budget paid calls reserve
  durably (fsync + rename) before the upstream request; ledger write failure means
  no call. Pending reserves left by a crash are reconciled on startup (`first_byte`
  commits the estimate, otherwise released), and a periodic loop rebuilds
  in-memory reservations from durable pending entries to detect drift.
  `/stats.named_budgets` exposes live
  spend and reservations. `budget_guard.warn_at` (default 0.8; 0 disables) adds
  `X-Librewrap-Budget-Warning`, `/metrics` warning gauges, `doctor` warnings and a
  `WARN` marker in `quotas` when spend+reserved reaches the threshold; requests are
  never denied by the soft warning. Named budgets also support `on_cap: block`
  (default), `downgrade` with `downgrade_to: <alias>` (routes to a cheaper
  non-`explicit_only` alias, headers `X-Librewrap-Downgraded-From/To`) or `warn`
  (allows the request with `X-Warning`). Ledger schema v3 stores int64 1/10000
  currency units and migrates v2 float ledgers on load. Optional per-model
  `cost_per_1m_cached_input` discounts local cost calculation for cached prompt
  tokens; reservation still uses full input price as an upper bound.
- **Paid tiers stay explicit.** Zero-cost pools reject paid models unless the
  alias binds a named budget; paid direct aliases require `budget_guard_enforced`
  or a named budget. `premium` is `explicit_only` and is never in a ladder.
- **Ladder escalation.** `librewrap/auto` tries tiers in order before the first
  byte: exhausted pool, capability gap or context gap moves to the next tier
  without wasting free quota (reasons limited by `escalate_on`); upstream 4xx
  client errors do not escalate; budget denial returns 402 `budget_exhausted` and
  stops unless the budget's `on_cap` is `downgrade` or `warn`. Sticky pins move
  to the escalated tier for the TTL when `restick_after_escalation: true`.
- **Selection & quotas.** `balanced` orders within a priority tier by remaining
  quota fraction, then UTC-day provider/model attempts; `latency` orders by
  observed average provider TTFT; `cost` orders by catalog input price (unknown
  prices last; free pools tie-break on headroom/load); `p2c` draws two candidates
  and promotes the better observed success/TTFT; `headroom` orders by leftover
  quota fraction times (1 - in-flight fraction). Per-class first-failure
  cooldowns (429 15s, 5xx 60s, network/timeout 90s) double per failure, cap at
  `max_cooldown_sec`, and apply downward jitter (`pool_health.jitter`, default
  0.2). Proactive RPM/RPD limits skip over-limit candidates; `Retry-After`/reset
  markers and provider-wide quota/key cooldowns are exposed in `/stats.provider_usage`.
- **Secrets and keyring.** API keys may stay as `${ENV}` references (`--env-file
  .env` fallback) or use `keyring:service/account` references resolved from the
  OS credential store (Windows Credential Manager, macOS Keychain, Linux
  `secret-tool`); config files keep only references. `doctor` warns when the
  keyring backend is unavailable.
- **Token estimates and privacy.** Preflight input estimates use the LLM0
  message-framing formula `sum(len(role) + len(content) + 4) / 4` with a raw-body
  fallback. Persisted state, ledger and recent-request schemas are checked by
  reflection tests to contain no body-capable fields: privacy enforced by schema
  tests, not by promise.
- **Failover.** Quota cooldowns without a reset hint back off exponentially from
  `max_cooldown_sec` to the 7-day quota cap (reset-canary half-open probes).
  Only before the first meaningful SSE `data:` chunk and before any
  client write, bounded by `failover_deadline_sec` (45 s). Optional alias or pool
  entry `max_ttft_sec` overrides the first-token wait and is independent of the
  failover deadline; reasoning-only SSE deltas reset that timer so thinking
  models are not cut off before their first content/tool token. After first byte,
  errors pass through unchanged; per-model `stream_idle_timeout_sec` overrides the
  default 90 s.
- **Observability.** Stream breaks are split by cause (`client_cancel`,
  `upstream_eof`, `upstream_reset`, `idle_timeout`, `write_error`, `other`);
  `client_cancel_ratio`, `provider_top1_share`, cached-token counters, sticky
  source counts and config reload outcomes are exposed in `/stats` and `/metrics`.
  Optional `logging.events_file` appends the same structured events as JSONL.
- **Sticky sessions, reload, state.** Sticky key chain: header →
  `prompt_cache_key`/`user` → `metadata.session_id`/`conversation_id` →
  conversation fingerprint → client hash. `sticky.mode: rendezvous` (opt-in)
  derives a stateless deterministic hash order over live candidates, so the same
  session key survives restarts without storing pins; default `pin` keeps the
  in-memory TTL pin and escalation re-stick. `watch_config`/`/admin/reload` swap
  config atomically; optional `server.state_file` persists candidate/provider
  cooldowns, key-index cooldown expiries, quota windows and load counters (no keys,
  prompts or sticky hashes).

## HTTP API

| Path | Behavior |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"0.11.2",...}` |
| `GET /v1/models` | Aliases with `context_length` and `max_output_tokens` |
| `POST /v1/chat/completions` | Raw JSON pass-through; SSE streaming supported |
| `GET /stats` | Counters, cooldowns, named budgets, provider usage and rate hints, per-key daily usage (`key_usage`), stream-break causes, cached/fresh prompt tokens, policy blocks (`policy_blocked_total`), cancelled cost (`cancelled_cost_total`), sticky sources, reload status, recent 50 requests |
| `GET /metrics` | Prometheus text metrics for counters, cooldowns, key pools, budgets, provider quotas, stream-break causes, client-cancel ratio and top-1 concentration; loopback or bearer like `/stats` |
| `POST /admin/reload` / `POST /admin/shutdown` | Hot reload or graceful stop; loopback or bearer |

Upstream non-retryable error bodies are scrubbed of credential-looking values
(`Authorization: Bearer ...`, `sk-...`, `api_key`/`secret` JSON fields and the
current provider key) before relay; successful responses are never modified.

Errors use the OpenAI API error format
(`{"error": {"message": "...", "type": "...", "code": "..."}}`): 400
`invalid_json`/`invalid_body`/`context_length_exceeded`/`no_tools_capable_model`/
`provider_filtered_out`, 401 `invalid_api_key`, 402
`budget_exhausted`/`payment_required`, 403 `forbidden`, 404 `model_not_found`,
429 `free_pool_exhausted`, 502 `upstream_unavailable`. Named-budget 402 responses
include `Retry-After` until the binding day/month rollover,
`X-Librewrap-Next-Reset`, and spent/cap details in the error message.

Per-request routing headers are never persisted: `X-Librewrap-Only-Providers` and
`X-Librewrap-Exclude-Providers` take comma-separated provider names, and
`X-Librewrap-Fallback: none` disables pool failover and ladder escalation for that
request (exactly one candidate/tier, honest failure). Excluding a pinned provider
re-pins the session on the next success. Response headers include `X-Request-ID`,
`X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
`X-Librewrap-Cost`, `X-Librewrap-TTFT-Ms`, `X-Librewrap-Tier`,
`X-Librewrap-Escalated`/`X-Librewrap-Escalation-Reason`,
`X-Librewrap-Next-Reset`, `X-Librewrap-Downgraded-From`/`X-Librewrap-Downgraded-To`,
`X-Librewrap-Budget-Remaining` (paid tiers), `X-Warning` (on_cap warn) and
`X-Librewrap-Budget-Warning` (at/above `warn_at`).

## Honest limitations

- Free tiers are tiny and change weekly; `docs/FREE_MODELS.md` is a manual,
  probe-assisted snapshot, not live discovery.
- After the first byte, upstream stream errors reach the client (~1% non-client
  breaks in observed logs; most logged aborts are client cancellations).
- Sticky pins are memory-only and reset on restart; per-key cooldowns persist
  only when `server.state_file` is configured.
- Legacy `budget_guard_enforced: true` aliases without a named budget keep
  in-memory reservations (not crash-durable); `doctor` warns about them and
  `librewrap migrate-budgets` converts them to named budgets with a config backup.
- Upstream 402 billing errors (`insufficient_credits`/`insufficient balance`) open a
  provider-wide `billing_blocked` cooldown (visible in `/stats`, `/metrics` and
  `doctor`); top up the account and wait for cooldown expiry.
- One currency per ledger: provider currencies must match `budget_guard.currency`
  (no FX conversion yet).
- OpenAI dialect only; no response cache, semantic cache or decomposition.
- Windows: run `-race` in WSL/CI; service starts manually or via Task Scheduler.

## Docs

- [`docs/ARCH.md`](docs/ARCH.md) — boundaries, request flow, invariants, failure table
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — layout, tests, verification gate, extension guide
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — verified providers, guards, prices
- [`docs/providers.json`](docs/providers.json) — machine-readable dated/sourced provider feed
- [`docs/TASKS.yaml`](docs/TASKS.yaml) — roadmap with machine-checkable verification commands
- [`docs/LAUNCH.md`](docs/LAUNCH.md) — launch checklist, awesome-go entry and reviewer responses
- [`examples/`](examples/README.md) — client recipes for OpenCode, Aider, Continue/Cursor, milk and local Ollama
- [`docs/FIELD_REPORT_2026-12.md`](docs/FIELD_REPORT_2026-12.md) — first 3 days: real traffic, cost and latency snapshot
- [`docs/FIELD_REPORT_2027-01.md`](docs/FIELD_REPORT_2027-01.md) — 6-day cumulative report and v0.9.3 process analysis
- [`CHANGELOG.md`](CHANGELOG.md) — release history
- [`config.example.yaml`](config.example.yaml) — full configuration schema
- [`CONTRIBUTING.md`](CONTRIBUTING.md) — PR gate, invariants, provider reports
- [`SECURITY.md`](SECURITY.md) — private reporting, threat model, invariants

```powershell
gofumpt -l .        # must print nothing
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```
