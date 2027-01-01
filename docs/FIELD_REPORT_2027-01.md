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

## Tokens and cost

Full window, successful requests:

- 264.7M prompt + 1.483M completion tokens (178.5:1 input:output, ~110.7k
  prompt tokens per request).
- Free tiers: 253.7M prompt + 1.416M completion tokens (255.1M total).
- Paid cheap escalation: 11.0M prompt + 67k completion tokens across 160
  requests (159 × `redmadrouter/qwen3.7-flash`, 1 × `redmadrouter/deepseek-v4-pro`).
- Actual spend: **47.70 RUB** — 0.069 RUB during the first free-only three days,
  then 47.63 RUB of explicit cheap escalation after free pools dried up.
- Equivalent spend at `deepseek-flash` pricing: ~9,330 RUB; at
  `deepseek-v4-pro` pricing: ~41,500 RUB. `unexpected_cost`: 0; silent paid
  fallback: 0.

v0.9.3 process (284 successful requests):

- 25.14M prompt + 113.6k completion tokens (221.4:1 input:output, ~88.5k
  prompt tokens per request).
- Free tiers 14.14M prompt + 46.5k completion tokens; paid cheap 10.99M prompt
  + 67.1k completion tokens for **47.68 RUB**.
- Cached prompt tokens: **20.92M = 83.2%** of all prompt tokens
  (`requesty` 95.9% cached, `redmadrouter` 75.8% cached).
- `bad_tool_json`: 0; `bad_tool_delta`: 0; `unexpected_cost`: 0.

## Budget Guard

- `cheap` named budget: daily limit 30 RUB, spent today **26.69 RUB**; monthly
  limit 600 RUB, spent month **47.68 RUB**; reservations 0 at snapshot.
- `premium` and global budgets: 0 requests, 0 spend.
- 4 × 402 `budget_exhausted` on 2027-01-01 21:09–21:11 UTC (00:09–00:11 MSK)
  with `attempts: 0`: the 30 RUB daily cap was not yet actually spent, but the
  upper-bound reservation estimate would have crossed it, so the guard failed
  closed before calling upstream.
- Conclusion: Budget Guard prevented silent over-cap spending and did not
  reject anything after the daily reserve window reset. Clients should send
  explicit `max_tokens`/`max_completion_tokens` to keep the reservation
  estimate tight; `on_cap: downgrade | warn` from v0.10 covers the same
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
  not failures.
- One broken tool-call JSON historically; none in v0.9.3 (`bad_tool_json`: 0,
  `bad_tool_delta`: 0).

## Conclusions

1. **Free-tier capacity is now the bottleneck, not proxy reliability.** The
   first three days were 98.0% successful for 0.069 RUB; by Jan 1 the free
   pools were mostly dry and the explicit cheap ladder carried 56% of
   successes for 47.7 RUB. Warm reserves and catalog freshness matter more
   than adding retry complexity.
2. **Budget Guard works and is fail-closed.** It stopped 4 requests on the
   30 RUB daily cap by reservation estimate (actual spend 26.69 RUB), kept
   `unexpected_cost` at 0 and never fell back to paid silently. Lower
   reservation with client `max_tokens`; use v0.10 `on_cap: downgrade | warn`
   when a hard stop is too blunt.
3. **Prompt caching is the biggest efficiency lever.** 83.2% of v0.9.3 prompt
   tokens were cache hits, so sticky/session affinity and cache-friendly
   routing pay off more than raw throughput.
4. **Cancellations dominate stream warnings.** 74 client stops vs 0 real
   upstream breaks in v0.9.3 (330 vs 12 in the full window). Treat client
   cancels separately from stream-break retries; watch paid-provider tail
   latency (p95 TTFT 8.61 s vs 5.53 s) and expose `max_ttft_sec`.
5. **Quality signals stayed clean:** 0 bad tool deltas/JSON and 0 unexpected
   cost in the v0.9.3 process; 4 provider quota markers (`quota_exhausted`).

## Reproduction

```powershell
Invoke-RestMethod http://127.0.0.1:18080/stats
Invoke-WebRequest http://127.0.0.1:18080/metrics
librewrap quotas
```
