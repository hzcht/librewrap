# librewrap

**English** | [Русский](README.ru.md)

A local OpenAI-compatible proxy for OpenCode and any other OpenAI client, shipped
as a single Go binary. Zero-cost pools provide load-balanced routing, failover,
sticky sessions and quota guards; paid `direct` aliases go through a Budget Guard
with a persistent ledger. The proxy is transport-only: it rewrites only `model`
and `stream_options.include_usage`.

```mermaid
flowchart LR
    C[OpenCode / client] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> A{Alias type}
    A -->|pool| S[Select: sticky pin → capability filter →<br/>health and quotas → strategy]
    S --> U[Upstream attempt]
    U -->|2xx / first SSE chunk| R[Relay response<br/>usage, TTFT, model pin]
    U -->|failure before first byte| F{Retry?}
    F -->|yes| S
    F -->|no| E[Relay error unchanged]
    A -->|direct: paid| B[Budget Guard reserve] --> P[Paid provider] --> L[(usage.json ledger)]
    LW <--> ST[(optional state snapshot)]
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
    Note over W: whole-provider cooldown for quota or 401/403
    Note over W: other providers tried first
    W->>B: next candidate
    B-->>W: 200 + first SSE data chunk
    W-->>C: stream relay (closes after stream_idle_timeout_sec idle)
    Note over W,C: no failover after first byte
    Note over W,C: 2 non-client stream breaks in 10 min put the candidate in cooldown
```

## Quick start

```powershell
Copy-Item config.example.yaml config.yaml   # local file excluded from Git; edit providers and aliases
# Keys go in .env or exported env vars: OPENROUTER_API_KEY=..., ANYAPI_API_KEY=...
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run
go run ./cmd/librewrap --config config.yaml --env-file .env
```

| Command | Purpose |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Check zero-cost models; paid models are skipped |
| `librewrap doctor [--json]` | Read-only checks of config, providers, budget and OpenCode |
| `librewrap opencode-config` | Print the `providers.librewrap` block for `opencode.jsonc` |
| `librewrap stop` / `restart` | Graceful stop or detached restart via PID file |
| `--stats` | Print the budget ledger as JSON |

## OpenCode setup

Run `librewrap opencode-config` and add the `providers.librewrap` block to
`~/.config/opencode/opencode.jsonc`. Model IDs (`librewrap/<key>`) and limits
follow the config; if `server.api_key` is unset, `apiKey` gets a placeholder value,
and no real secrets are embedded. `doctor` checks the block against the loaded
config. Do not reuse one static `X-Session-ID` value for all sessions: the pinning
key comes from `sticky.header` (`X-Session-ID` by default), body fields or a
conversation fingerprint.

## Behavior

- **Transport-only.** The proxy rewrites only `model` and
  `stream_options.include_usage`; it never edits prompts, trims context, caches
  responses or decomposes tasks.
- **Zero-cost pools.** Paid models cannot enter pools; they require a `direct`
  alias with `budget_guard_enforced: true`. The proxy never falls back to a paid
  model.
- **Failover.** Allowed only before the first meaningful SSE `data:` chunk and
  before any bytes are written to the client, within `failover_deadline_sec` (45 s).
  After the first byte, upstream errors pass through unchanged; idle streams close
  after `stream_idle_timeout_sec` (90 s).
- **Selection.** In `balanced` (default in `config.example.yaml`), the pinned model
  is tried first; remaining candidates within a priority tier are ordered by
  attempts in the current UTC day, first per provider, then per model.
  `round_robin` and `priority` are also available.
- **Health and quotas.** 429, 5xx, missing capabilities and timeouts put a candidate
  in cooldown (`rate_limited`, `timeout`, `capability`, `upstream_error`). Quota
  errors put the whole provider in `quota_exhausted` cooldown until reset (capped
  at 7 days); 401/403 with a single key puts the whole provider in `key_invalid`.
  Proactive `max_requests_per_minute` and `max_requests_per_day` limits guard free
  tiers; an exhausted pool returns 429 `free_pool_exhausted` with `Retry-After`.
- **Sticky sessions.** Key source: `sticky.header` → `prompt_cache_key`/`user` →
  `metadata.session_id`/`conversation_id` → conversation fingerprint with
  compaction lineage → client hash. The pin follows the model that actually served
  the request.
- **Budget Guard.** Before a paid call, reserves an upper cost estimate; after the
  response, commits the actual `usage.cost` (when `trust_usage_cost: true`) or the
  estimate. Replaces the `usage.json` ledger atomically under a mutex. Every
  provider's currency must match `budget_guard.currency`.
- **Routing and limits.** Multi-key rotation from `api_keys` (`${ENV}` references
  only), per-provider `max_in_flight` concurrency cap, and explicit
  `proxy.url`/`proxy_url` (`http`, `https`, `socks5`, `direct`, `env`).
- **Optional state.** When `server.state_file` is set, balanced load counters,
  local quota windows, active cooldowns and stream-break timestamps persist across
  restarts; no keys, prompts or sticky hashes. Corrupt files are ignored.

## HTTP API

| Path | Behavior |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"...","started_at":"..."}` |
| `GET /v1/models` | Aliases with `context_length` and `max_output_tokens` |
| `POST /v1/chat/completions` | Raw JSON pass-through; SSE streaming supported |
| `GET /stats` | Counters, cooldowns, provider usage, last 50 requests; loopback or bearer access |
| `POST /admin/reload` | Reload `.env` and config with an atomic swap; same access rule |
| `POST /admin/shutdown` | Graceful shutdown; same access rule |

Errors use the OpenAI API error format
(`{"error": {"message": "...", "type": "...", "code": "..."}}`): 400
`invalid_json`/`invalid_body`/`context_length_exceeded`/`no_tools_capable_model`,
401 `invalid_api_key`, 402 `payment_required`, 403 `forbidden`, 404
`model_not_found`, 429 `free_pool_exhausted`, 502 `upstream_unavailable`. Other
non-retryable upstream errors are relayed unchanged. Responses carry
`X-Request-ID`, `X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
`X-Librewrap-Cost` (reserved cost estimate) and `X-Librewrap-TTFT-Ms`.

## Docs

- [`docs/ARCH.md`](docs/ARCH.md) — boundaries, request flow, invariants, failure table
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — layout, tests, verification gate, extension guide
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — verified providers, local guards, prices
- [`CHANGELOG.md`](CHANGELOG.md) — release history
- [`config.example.yaml`](config.example.yaml) — full configuration schema

```powershell
gofumpt -l .        # must print nothing
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```
