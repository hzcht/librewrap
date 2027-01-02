# Field report — December 2026 / January 2027

Real OpenCode traffic through librewrap on a Windows desktop, 2026-12-27 23:01
to 2027-01-02 00:11 (+03:00). Sources: `data/librewrap.log` (structured JSON),
live `/stats` and `/metrics` of the v0.9.3 process started 2027-01-01 03:50 MSK
(20.9 h uptime at snapshot). No prompts or keys were logged.

## Request outcomes

Cumulative log window (2,444 completed requests):

| Metric | Value |
|---|---:|
| HTTP 200 | 2,390 (97.8%) |
| HTTP 429 (`free_pool_exhausted`) | 28 |
| HTTP 502 (`upstream_unavailable`) | 20 |
| HTTP 402 (`budget_exhausted`) | 4 |
| HTTP 422 (`upstream_error`) | 1 |
| HTTP 400 (`context_length_exceeded`) | 1 |
| Requests needing >1 attempt | 110 |
| Rescued to 200 by failover | 65 |
| Max attempts in one request | 14 |

Daily split:

| Day (+03:00) | Completed | 200 | Errors |
|---|---:|---:|---:|
| 2026-12-27 | 58 | 58 | 0 |
| 2026-12-28 | 492 | 471 | 21 |
| 2026-12-29 | 23 | 21 | 2 |
| 2026-12-30 | 800 | 797 | 3 |
| 2026-12-31 | 265 | 264 | 1 |
| 2027-01-01 | 676 | 657 | 19 |
| 2027-01-02 (00:00–00:11) | 130 | 122 | 8 |

Current v0.9.3 process (311 requests, 284 × 200 = 91.3%):
18 × 429 `free_pool_exhausted`, 5 × 502 `upstream_unavailable`,
4 × 402 `budget_exhausted`; 32 retried, 9 rescued, max 8 attempts.

Attempt distribution: before 2027-01-01 UTC, 1,638 requests averaged 1.11
attempts (73 retried, 51 rescued, max 14); since Jan 1 UTC, 806 requests
averaged 1.13 attempts (37 retried, 14 rescued, max 8; 4 policy blocks at 0
attempts). The dead free pool did not increase average attempts.

## Tokens and cost

Full window, successful requests:

- 264.7M prompt + 1.483M completion tokens (178.5:1 input:output, ~110.7k
  prompt tokens per request).
- Free tiers: 253.7M prompt + 1.416M completion tokens (255.1M total).
- Paid cheap escalation: 11.0M prompt + 67k completion tokens across 160
  requests (159 × `redmadrouter/qwen3.7-flash`, 1 × `redmadrouter/deepseek-v4-pro`).
- Actual spend: **47.6986 RUB** — 0.0156 RUB on Dec 28 (one `deepseek-v4-pro`
  call) plus 47.6830 RUB in the v0.9.3 process; the two log windows add up
  exactly, with no ledger drift.
- Equivalent spend at `deepseek-flash` pricing: ~9,330 RUB (~196×); at
  `deepseek-v4-pro` pricing: ~41,500 RUB (~870×). `unexpected_cost`: 0; silent
  paid fallback: 0.

v0.9.3 process (284 successful requests):

- 25.14M prompt + 113.6k completion tokens (221.4:1 input:output, ~88.5k
  prompt tokens per request).
- Free tiers 14.14M prompt + 46.5k completion tokens; paid cheap 10.99M prompt
  + 67.1k completion tokens for **47.68 RUB**.
- Prompt decomposition: **cached_prompt_tokens is a subset of prompt_tokens**
  (OpenAI semantics), not additive. Denominator for cache share is total 25.14M
  prompt tokens (14.14M free + 10.99M paid): **20.92M cached = 83.2%**, fresh
  input = **4.22M = 16.8%**. By provider: `requesty` 10.88M/11.35M cached
  (95.9%), `redmadrouter` 8.33M/10.99M (75.8%), `heli` 0.63M/1.34M (46.8%),
  `zveno` 1.07M/1.42M (75.8%).
- `bad_tool_json`: 0; `bad_tool_delta`: 0; `unexpected_cost`: 0.

## Budget Guard

- `cheap` named budget: daily limit 30 RUB, spent today **26.69 RUB**; monthly
  limit 600 RUB, spent month **47.68 RUB**; reservations 0 at snapshot.
- `premium` and global budgets: 0 requests, 0 spend.
- 4 × 402 `budget_exhausted` on 2027-01-01 21:09–21:11 UTC (00:09–00:11 MSK)
  with `attempts: 0`: the 30 RUB daily cap was not yet actually spent, but the
  upper-bound reservation estimate would have crossed it, so the guard failed
  closed before calling upstream.
- The 402 response now includes `Retry-After` until the binding day/month
  boundary, `X-Librewrap-Next-Reset`, and spent/cap details in the error body.
  Budget Guard prevented silent over-cap spending; clients should still send
  explicit `max_tokens`/`max_completion_tokens` to keep the reservation
  estimate tight, and v0.10 `on_cap: downgrade | warn` covers the same
  mid-session cap scenario more softly.

## Latency

| Metric | Window | p50 | p95 | p99 | Max |
|---|---|---:|---:|---:|---:|
| TTFT (ms, logged 200s) | full | 1,431 | 5,530 | 17,675 | 183,694 |
| Duration (ms, 200s) | full | 4,273 | 46,529 | 121,113 | 623,632 |
| TTFT (ms, 200s) | v0.9.3 | 1,296 | 8,613 | 23,645 | 42,631 |
| Duration (ms, 200s) | v0.9.3 | 3,069 | 23,675 | 52,441 | 72,620 |

v0.9.3 average TTFT by provider (successful requests):

| Provider | Requests | Avg TTFT | Notes |
|---|---:|---:|---|
| requesty | 101 | 1.52 s | 65 client cancels |
| redmadrouter | 159 | 2.85 s | paid `qwen3.7-flash`, 0 cancels |
| heli | 12 | 4.83 s | 9 client cancels |
| zveno | 11 | 6.38 s | |
| neuralgate | 1 | 42.63 s | single slow success |

The paid-heavy process raised p95 TTFT (8.61 s vs 5.53 s full window): larger
paid prompts and `qwen3.7-flash` latency, while median TTFT stayed near 1.3 s.

## Provider concentration

Full window, successful requests (2,390): `kilo` 1,289 (53.9%),
`tokenharbor` 321 (13.4%), `requesty` 291 (12.2%), `redmadrouter` 160 (6.7%),
`anyapi` 137 (5.7%), `openrouter` 86, `heli` 46, `bynara` 31, `zveno` 22,
`neuralgate` 3, `groq` 2, `googleai` 1, `orcarouter` 1. 13 of 21 configured
providers carried load.

v0.9.3 process shows the free-pool shift: `redmadrouter` 159 (56.0%),
`requesty` 101 (35.6%), `heli` 12, `zveno` 11, `neuralgate` 1; top-1 share
56.0%. Attempt failures: `kilo` 0/8, `tokenharbor` 0/19, `anyapi` 0/14,
`openrouter` 0/6, `heli` 12/14, `zveno` 11/13, `neuralgate` 1/4, `requesty`
101/12, `redmadrouter` 159/2. Free quotas were widely dry or rate-limited;
`requesty` hit 200/200 of its daily guard, `neuralgate` 5/5, `heli` 36/100.

## Streams and cancellations

- Full window: 342 `stream ended with error after first byte` warnings — 330
  `context canceled` (client stops), 8 unexpected EOF, 4 TCP resets. Real
  upstream breaks after first byte: **12 / 2,444 = 0.5%** (all before Jan 1).
- v0.9.3 process: **0 real stream breaks**, 74 client cancellations (23.8% of
  311 requests; 65 on `requesty`, 9 on `heli`), `stream_breaks_total`: 0,
  `client_cancels_total`: 74. These are normal OpenCode stop/cancel behavior,
  not failures. All 74 cancels were on zero-cost providers, so
  `cancelled_cost_total = 0 RUB`; `redmadrouter/qwen3.7-flash` had 0 cancels.
  The metric is now persisted for future paid-tier cancel cost.
- Policy vs upstream split: of 311 v0.9.3 requests, 284 succeeded (91.3%),
  23 failed upstream (18 × 429 + 5 × 502 = 7.4%) and 4 were policy-blocked
  (402 `budget_exhausted`). Excluding policy blocks, upstream success was
  284 / 307 = 92.5%. `/stats.policy_blocked_total` and
  `librewrap_policy_blocked_total` now separate policy blocks from upstream
  failures.
- One broken tool-call JSON historically; none in v0.9.3 (`bad_tool_json`: 0,
  `bad_tool_delta`: 0).

## Conclusions

1. **Free-tier capacity is now the bottleneck, not proxy reliability.** The
   first three days were 98.0% successful for 0.016 RUB; by Jan 1 the free
   pools were mostly dry and the explicit cheap ladder carried 56% of
   successes for 47.7 RUB. Warm reserves and catalog freshness matter more
   than adding retry complexity.
2. **Budget Guard works and is fail-closed.** It stopped 4 requests on the
   30 RUB daily cap by reservation estimate (actual spend 26.69 RUB), kept
   `unexpected_cost` at 0 and never fell back to paid silently. The 402 now
   gives a concrete `Retry-After`/reset schedule and spent/cap details. Lower
   reservation with client `max_tokens`; use v0.10 `on_cap: downgrade | warn`
   when a hard stop is too blunt.
3. **Prompt caching is the biggest efficiency lever.** 83.2% of total prompt
   tokens (20.92M of 25.14M) were cache hits, so byte-stable pass-through,
   sticky/session affinity and cache-friendly routing pay off more than raw
   throughput. Escalation changes provider cache, so estimate/route should
   eventually price the cold-prefix cost of escalation.
4. **Cancellations dominate stream warnings, but cost 0 RUB here.** 74 client
   stops vs 0 real upstream breaks in v0.9.3 (330 vs 12 in the full window),
   all on free providers; `cancelled_cost_total = 0`. Treat client cancels
   separately from stream-break retries; watch paid-provider tail latency
   (p95 TTFT 8.61 s vs 5.53 s) and expose `max_ttft_sec`.
5. **Quality signals stayed clean:** 0 bad tool deltas/JSON and 0 unexpected
   cost in the v0.9.3 process; 4 provider quota markers (`quota_exhausted`).

## Reproduction

```powershell
Invoke-RestMethod http://127.0.0.1:18080/stats
Invoke-WebRequest http://127.0.0.1:18080/metrics
librewrap quotas
```
