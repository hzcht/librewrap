# librewrap

**English** | [Русский](README.ru.md)

Single-binary local OpenAI-compatible proxy for OpenCode and any OpenAI client.
Zero-cost pools with balanced routing, failover, sticky sessions and quota handling;
paid direct aliases stay behind a persistent Budget Guard. Transport-only: only
`model` and `stream_options.include_usage` are rewritten.

```mermaid
flowchart LR
    C[OpenCode / client] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> A{Alias}
    A -->|pool| S[Select: sticky pin → capability filter →<br/>health/cooldowns → proactive quotas → strategy]
    S --> U[Upstream attempt]
    U -->|2xx / first SSE chunk| R[Relay response<br/>usage, TTFT, sticky pin]
    U -->|failure before first byte| F{Retryable?}
    F -->|yes| S
    F -->|no| E[Relay upstream error]
    A -->|direct paid| B[Budget Guard reserve] --> P[Paid upstream] --> L[(usage.json ledger)]
    LW <--> ST[(optional state file)]
```

```mermaid
sequenceDiagram
    participant C as Client
    participant W as librewrap
    participant A as Candidate A
    participant B as Candidate B
    C->>W: chat completion
    W->>A: attempt (failover_deadline_sec)
    A-->>W: 429 quota / 5xx / timeout
    Note over W: candidate cooldown, provider-wide cooldown for quota or 401/403
    Note over W: other providers tried first
    W->>B: next candidate
    B-->>W: 200 + first SSE data chunk
    W-->>C: stream relay (stream_idle_timeout_sec after first byte)
    Note over W,C: no failover after first byte
    Note over W,C: 2 non-client stream breaks in 10 min cool the candidate
```

## Quick start

```powershell
Copy-Item config.example.yaml config.yaml   # gitignored; edit providers/aliases
# Keys go to .env or exported env: OPENROUTER_API_KEY=..., ANYAPI_API_KEY=...
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run
go run ./cmd/librewrap --config config.yaml --env-file .env
```

| Command | Purpose |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Check zero-cost models; paid skipped |
| `librewrap doctor [--json]` | Read-only config, provider, budget and OpenCode checks |
| `librewrap opencode-config` | Print `providers.librewrap` block for `opencode.jsonc` |
| `librewrap stop` / `restart` | Graceful stop or detached restart via PID file |
| `--stats` | Print budget ledger JSON |

## OpenCode wiring

Run `librewrap opencode-config` and merge the `providers.librewrap` block into
`~/.config/opencode/opencode.jsonc`. It derives model IDs (`librewrap/<key>`) and
limits from the config, uses a dummy `apiKey` unless `server.api_key` is set, and
never embeds real secrets. `doctor` compares the provider entry with the loaded
config. Do not set a static `X-Session-ID` header: sticky sessions use
`prompt_cache_key`/`user`/`metadata` or a conversation fingerprint.

## Behavior

- **Transport-only.** Only `model` and `stream_options.include_usage` are rewritten;
  no prompt rewriting, trimming, semantic cache or task decomposition.
- **Zero-cost pools.** Paid models are rejected in pools; they require a `direct`
  alias with `budget_guard_enforced: true`. There is no paid fallback.
- **Failover.** Only before the first meaningful SSE `data:` chunk and before any
  client write; bounded by `failover_deadline_sec` (45 s). After the first byte
  errors pass through; idle streams close after `stream_idle_timeout_sec` (90 s).
- **Selection.** `balanced` (default in example): within priority tiers, fewest
  UTC-day attempts per provider, then per model; sticky pin first. Also
  `round_robin` and `priority`.
- **Health and quotas.** 429/5xx/capability/timeout failures open candidate
  cooldowns (`rate_limited`, `timeout`, `capability`, `upstream_error`); quota
  errors open a provider-wide `quota_exhausted` cooldown until reset (≤7 d);
  single-key 401/403 opens provider-wide `key_invalid`. Proactive
  `max_requests_per_minute`/`max_requests_per_day` guard free tiers; exhausted pools
  return 429 `free_pool_exhausted` with `Retry-After`, never paid.
- **Sticky sessions.** Header → `prompt_cache_key`/`user` →
  `metadata.session_id`/`conversation_id` → conversation fingerprint with
  compaction lineage → client hash. Pin follows the model that served.
- **Budget Guard.** Reserve upper bound before paid calls, commit actual
  `usage.cost` (when `trust_usage_cost: true`) or fallback estimate; ledger
  `usage.json` is replaced atomically under a mutex. All currencies equal
  `budget_guard.currency`.
- **Routing and limits.** Multi-key rotation (`api_keys` `${ENV}`), per-provider
  `max_in_flight`, explicit `proxy.url`/`proxy_url` (http/https/socks5/direct/env).
- **Optional state.** `server.state_file` persists balanced load counters,
  proactive quota windows, active cooldowns and stream-break timestamps across
  restarts; no keys, prompts or sticky hashes. Corrupt files are ignored.

## HTTP API

| Path | Behavior |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"...","started_at":"..."}` |
| `GET /v1/models` | Aliases with `context_length` / `max_output_tokens` |
| `POST /v1/chat/completions` | Raw JSON pass-through, streaming SSE supported |
| `GET /stats` | Counters, cooldowns, provider usage, recent 50 requests; loopback or bearer |
| `POST /admin/reload` | Re-read fresh `.env` + config, atomic swap; same access rule |
| `POST /admin/shutdown` | Graceful shutdown; same access rule |

Errors use the OpenAI envelope:
400 `invalid_json`/`invalid_body`/`context_length_exceeded`/`no_tools_capable_model`,
401 `invalid_api_key`, 402 `payment_required`, 403 `forbidden`, 404 `model_not_found`,
429 `free_pool_exhausted`, 502 `upstream_unavailable`; other non-retryable upstream
errors are relayed as-is. Responses carry `X-Request-ID`, `X-Librewrap-Provider/Model/
Attempts/Cost` (reserved estimate) and `X-Librewrap-TTFT-Ms`.

## Docs

- [`docs/ARCH.md`](docs/ARCH.md) — boundaries, request flow, invariants, failure table
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — layout, tests, gate, extension guide
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — verified providers, local guards, prices
- [`CHANGELOG.md`](CHANGELOG.md) — release history
- [`config.example.yaml`](config.example.yaml) — full configuration schema

```powershell
gofumpt -l .        # must print nothing
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```

Out of scope: model auto-discovery, response/semantic cache, web UI, Prometheus,
Windows Service, non-OpenAI upstream dialects. `tokens.txt`, `config.yaml`, `.env`
and `data/` are gitignored.
