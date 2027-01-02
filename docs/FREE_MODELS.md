# Providers and models

Manual verification snapshot from 2026-12-28, extended 2027-01-02 with the new
provider entries from `tokens.txt` (`GET /models`, small chat/tool/SSE probes).
`config.yaml` is the runtime source of truth; this file records what was verified
and why some providers are not routed. Quotas, model ids and prices change:
re-check with `librewrap probe --tools --stream` and `librewrap doctor` before relying on a
model. No secrets are stored here.

A machine-readable, dated and sourced feed of the same free providers is
available at [`docs/providers.json`](providers.json)
(`schema: librewrap.providers.v2`, updated 2027-01-02). Model entries carry
models.dev-aligned `limit`, `cost`, `capabilities` and `modalities` metadata
where matched; refresh offline with
`librewrap catalog enrich --from models.dev.json --out docs/providers.json`.

## Free pools

Zero-cost providers routed into `librewrap/free`, `librewrap/free-fast` and/or
`librewrap/free-reasoning`. All are zero-cost in `config.yaml`; the listed local request
guards are conservative in-memory estimates configured in `config.yaml`, not exact
provider quotas.

| Provider | Base URL | Routed models | Verified notes / local guard |
|---|---|---|---|
| tokenharbor | `https://tokenharbor.ai/v1` | `deepseek-v4-flash:free`, `deepseek-v4.1-flash:free`, `mimo-v2.6-flash:free`, `mimo-v2.5:free` | 7-day rolling free allowance; observed `429 free_tier_limit_reached` (next reset 2027-01-03 15:13 UTC) |
| openrouter | `https://openrouter.ai/api/v1` | `nvidia/nemotron-3.5-lightning:free`, `nvidia/nemotron-3.5-super-vl:free`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free`, `recursive/flint-v1.1:free`; meta `openrouter/free` only in `librewrap/free-router` | 50 requests/day free tier (resets at UTC midnight); observed `429 free-models-per-day`; guard: 50/day |
| anyapi | `https://api.anyapi.ai/v1` | `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free`, `nvidia/nemotron-3.5-lightning:free` | Tools/stream ok; shared free-tier cap; `usage.cost=0` reported |
| heli | `https://getheli.ru/v1` | `nvidia/nemotron-3.5-super-vl:free`, `nvidia/nemotron-3.5-lightning:free`, `recursive/flint-v1.1:free`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free` | Free limits 10 RPM / 100 RPD; guard: 10/min, 100/day |
| neuralgate | `https://api.neuralgate.ru/v1` | `nvidia/nemotron-3.5-super-vl:free`, `nvidia/nemotron-3.5-lightning:free`; meta `neuralgate/free` only in `librewrap/free-router` | 5 RPD without balance (50 RPD with balance); guard: 5/day |
| kilo | `https://api.kilo.ai/api/gateway` | `nvidia/nemotron-3.5-lightning:free`, `nvidia/nemotron-3.5-super-vl:free`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free`, `recursive/flint-v1.1:free`, `upstage/solar-mini-4-5-free`, `stealth/glyph-cluster`, `liquid/lfm-3-1.7b:free`; meta `openrouter/free`, `kilo-auto/free` only in `librewrap/free-router` | Chat ok with `usage.cost=0`; gateway base URL has no `/v1` |
| iri | `https://api-ru.agi-iri.ru/v1` | `verstak/free` | ~5 free requests/day; 262K context; tools verified; guard: 5/day |
| aethercomputee | `https://api.aethercomputee.com/v1` | `solar-pro-4` | 128K context; free tier includes a data-training warning; other free models require a dashboard claim |
| requesty | `https://router.requesty.ai/v1` | `nvidia/nemotron-3.5-lightning-30b-a3b`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning`, `google/gemma-4-31b-it` | 20 RPM / 200 RPD; guard: 20/min, 200/day |
| googleai | `https://generativelanguage.googleapis.com/v1beta/openai` | `gemini-3.5-flash-lite`, `gemini-3.1-flash-lite`, `gemini-3.6-flash`, `gemini-3.5-flash`, `gemini-4-hydrogen`, `gemini-flash-lite-latest` | Free tier has per-project quotas and may use free prompts for product improvement; context/output metadata is conservative |
| pollinations | `https://text.pollinations.ai/openai` | `openai-fast` | Free; TLS has been slow/intermittent; only in `librewrap/free-fast` (priority 4) |
| groq | `https://api.groq.com/openai/v1` | `qwen/qwen3.8-27b`, `openai/gpt-oss-20b`, `openai/gpt-oss-120b` | Free developer tier is rate-limited; `/models` lists paid rates |
| orcarouter | `https://api.orcarouter.ai/v1` | `deepseek/deepseek-v4.1-flash-1214-free`, `z-ai/glm-5.3-flash-free` | Chat/tools verified; meta `orcarouter/free` returned `402 free_quota_exhausted` and is not wired |
| tokenrouter | `https://api.tokenrouter.com/v1` | `deepseek/deepseek-v4.1-flash-1214-free` | Low rate limit (observed 429 under burst); conservative guard: 5/min |
| bynara | `https://router.bynara.id/v1` | `glm-5.3-flash-free`, `mistral-medium-free` | Chat/tools verified; `gpt-6-luna-free` needs a higher tier; `/models` exposes IDR PAYG metadata, verify the account stays on free tier |
| zveno | `https://api.zveno.ai/v1` | `nvidia/nemotron-3.5-super-vl:free`, `nvidia/nemotron-3.5-lightning:free`, `recursive/flint-v1.1:free`, `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free` | 429 under probe bursts; conservative guard: 6/min |
| dlnew | `https://api.dl.new/v1` | `deepseek/deepseek-v4.1-flash-1214` | New 2027-01-02: `/models` marks `access: free`; 1M context / 65k output; chat, tools, SSE `include_usage` verified; one transient 503 during burst |
| ovhkepler | `https://oai.endpoints.kepler.ai.cloud.ovh.net/v1` | `DeepSeek-V4.1-Flash-1017`, `Qwen3.6-27B`, `gpt-oss-120b`, `gemma-4-26b-a4b`, `qwen3.6-35b-a3b` | New 2027-01-02: keyless (`keyless: true`, no `Authorization`); anonymous chat/SSE verified then `429 API rate limit exceeded` after repeated probes; headers advertise `x-ratelimit-limit-year: 1`; keep low priority |
| flopmesh | `https://api.flopmesh.com/v1` | `qwen/qwen2.5-14b-instruct`, `qwen/qwen3-14b`, `qwen/qwen3-32b-fp8`, `qwen/qwen3-4b`, `qwen/qwen3-8b` | New 2027-01-02: free key obtained from `POST /v1/free/keys` (stored in `.env`); models priced 0, 16k-40k context, no tool support; observed `429`/`503` miner overload — lowest priority |

All pooled free providers use `max_in_flight: 4` in the local config. `librewrap/free`
and `librewrap/free-fast`/`librewrap/free-reasoning` use `strategy: balanced`; meta-routers
stay in the explicit opt-in `librewrap/free-router` pool.

## Configured but not routed

- cohere (`https://api.cohere.com/compatibility/v1`, `models_url:
  https://api.cohere.com/v1/models`): `command-a-03-2025`, `command-a-plus-05-2026`,
  `command-a-reasoning-08-2025`. `/v1/models` works for `doctor`, but chat returned 403
  HTML after an initial 200 (WAF/trial throttling); kept out of pools until stable.

## Checked 2027-01-02 but not routed

All keys below came from `tokens.txt`; no provider was added to a free pool without
zero-cost verification.

- **runcrate** (`https://api.runcrate.ai/v1`): key listed 113 models with per-token
  USD pricing; chat returned `402 Free requests are off; add credit (from $20)`.
  `RUNCRATE_API_KEY` is kept in `.env` for later.
- **llm7** (`https://api.llm7.io/v1`): keyless URL returns 69 USD-priced models, but
  chat requires `Authorization: Bearer` (`401 Missing API key`); a token from
  `token.llm7.io` dashboard is needed.
- **ollama** (`https://ollama.com/v1`): key lists 31 models, but chat returned
  `402 Add usage credits or subscribe`.
- **mistral** (`https://api.mistral.ai/v1`): key lists 55 models, chat returned
  `402 subscription required`.
- **zai** (`https://api.z.ai/api/paas/v4`): 13 models, chat `429 insufficient balance`.
- **bai** (`https://api.b.ai/v1`): 80 models, chat `400 credit insufficient balance: 0`.
- **huggingface** (`https://router.huggingface.co/v1`): 107 models, every provider
  `is_free: false`; chat `402 Add a card ... $0.10 monthly credits`.
- **agentrouter** (`https://agentrouter.org/v1`): `/models` and chat return
  `401 unauthorized client detected` with the provided key.
- **aitunnel** (`https://api.aitunnel.ru/v1`): key works (486 models, chat 200,
  `usage.cost`/`usage.cost_rub` in RUB, balance ~499.98 RUB) but it is a paid
  provider; kept out of free pools.
- **cloudflare** (`https://api.cloudflare.com`): token verifies active, but
  `/client/v4/accounts` is empty and no Workers AI account id is available.
- **replicate** (`https://api.replicate.com`): prediction API, not OpenAI chat
  completions.
- **treg** (`https://treg.to/llms.txt` + team token): tool catalog/gateway, not an
  LLM chat provider.
- **redmadrouter**: both keys in `tokens.txt` return `200 /v1/models`; the second
  key is wired as `REDMADROUTER_API_KEY_2` in `api_keys` for multi-key rotation.

## Paid direct aliases

Budget Guard is enforced for every alias below (`budget_guard_enforced: true`, fallback
disabled, one candidate). Prices are RUB per 1M tokens from 2026-12-28; FX conversion
for USD lists used 81.9 RUB/USD. Verify current prices before spending.

| Alias | Provider / model | Context / max output | Input / output RUB per 1M | Status |
|---|---|---|---|---|
| `librewrap/premium` | redmadrouter / `deepseek-v4-pro` | 1,000,000 / 16,384 | 154.2409 / 462.7226 | Works; `trust_usage_cost: true`, provider `usage.cost` verified in RUB (~0.0156 RUB for 88+5 tokens) |
| `librewrap/deepseek` | deepseek / `deepseek-v4-pro` | 1,048,576 / 393,216 | 108.108 / 324.324 | `402 Insufficient Balance` until the account is topped up |
| `librewrap/deepseek-flash` | deepseek / `deepseek-flash` | 1,048,576 / 393,216 | 24.57 / 98.28 | `402 Insufficient Balance` until topped up |
| `librewrap/openai` | openai / `gpt-6.2-sol` | 1,050,000 / 128,000 | 163.8 / 819.0 | Key valid; chat returns 429 insufficient quota; newer OpenAI models expect `max_completion_tokens`, not `max_tokens` (the proxy does not rewrite it) |
| `librewrap/openai-astra` | openai / `gpt-6.3-astra` | 1,050,000 / 128,000 | 655.2 / 3276.0 | Same as above |

`assumed_max_output_tokens: 16384` covers ordinary requests; when a client omits
`max_tokens`, paid models with larger output limits trigger a `doctor` warning because
reservation can under-estimate. Clients should send `max_tokens` / `max_completion_tokens`
for tight budget reservation.

## Blocked by provider account or protocol

Keys are present in `tokens.txt`/`.env`, but these cannot serve zero-cost OpenAI chat
through librewrap right now:

- AITUNNEL: `/models` 200; only `raven-1-free` looks free but is not a chat model
  (400); catalog has no pricing metadata.
- Mistral: `402 billing_no_api_budget_configured` (subscription required).
- Z.AI: `429 1113` insufficient balance on `glm-5.3-flash`/`flashx`.
- B.AI: `400 credit insufficient balance` / `403 deposit required`.
- Ollama Cloud: `402` add credits or subscribe.
- HuggingFace Router: `402` add a card to get monthly credits.
- AgentRouter: `/v1/models` 401 unauthorized client.
- Cloudflare: token verifies, `/accounts` is empty (needs account ID; not an OpenAI
  base URL).
- Replicate: async predictions API, not OpenAI chat completions.

## Operations

- Probe all configured zero-cost models with
  `librewrap probe --config config.yaml --env-file .env --tools --stream`; paid models are
  skipped. `doctor` checks `/models` reachability only, not chat quotas.
- Known quota errors (`free_tier_limit_reached`, `insufficient_quota`,
  `free_quota_exhausted`, `insufficient balance`, `add credits`, ...) park the whole
  provider until the reported reset (max 7 days) and are visible in
  `/stats.provider_cooldowns`; proactive local guards are visible in
  `/stats.provider_usage`.
