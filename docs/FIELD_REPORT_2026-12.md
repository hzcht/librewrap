# Field report — December 2026

Real OpenCode traffic through librewrap on a Windows desktop, 2026-12-27 23:01
to 2026-12-30 16:30 (+03:00). Source: `data/librewrap.log` (structured JSON),
live `/stats` and `/metrics` of the process running v0.8.0. No prompts or keys
were logged.

## Request outcomes

| Metric | Value |
|---|---:|
| Completed requests | 809 |
| HTTP 200 | 786 (97.2%) |
| HTTP 502 (`upstream_unavailable`) | 13 |
| HTTP 429 (`free_pool_exhausted`) | 8 |
| HTTP 422 | 1 |
| HTTP 400 | 1 |
| Requests needing >1 attempt | 41 |
| Rescued to 200 by failover | 22 |
| Max attempts in one request | 6 |

Daily split:

| Day | Completed | 200 | Errors |
|---|---:|---:|---:|
| 2026-12-27 | 58 | 58 | 0 |
| 2026-12-28 | 492 | 471 | 21 |
| 2026-12-29 | 23 | 21 | 2 |
| 2026-12-30 | 236 | 236 | 0 |

The current process served 243/243 successful requests in its last 24 hours.

## Tokens and cost

- 77.3M prompt tokens and 0.876M completion tokens across successful requests
  (88:1 input:output, ~98k prompt tokens per request).
- Actual spend: 0.069 RUB; `unexpected_cost`: 0; silent paid fallback: 0.
- Equivalent spend at deepseek-v4-flash pricing: ~2,790 RUB.
- Equivalent spend at deepseek-v4-pro pricing: ~12,150 RUB.
- `cheap` and `premium` aliases had 0 requests during the measured process; the
  free pool covered the full load.

Because agent traffic is dominated by input tokens, the input price is the tier
cost. The README budget-ladder table now uses the measured ~120k input / ~930
output per call instead of a 60k/2k estimate.

## Latency

| Metric | p50 | p90 | p95 | p99 | Max |
|---|---:|---:|---:|---:|---:|
| TTFT (ms, 200 responses) | 1,145 | 3,074 | 4,861 | 17,953 | 183,694 |
| Duration (ms, all completed) | 7,200 | 58,855 | 92,515 | 161,654 | 623,632 |

Average TTFT by provider (successful requests):

| Provider | Avg TTFT |
|---|---:|
| kilo | 1.43 s |
| requesty | 2.20 s |
| anyapi | 3.33 s |
| openrouter | 12.44 s |
| googleai | 32.31 s |
| heli | 34.87 s |

## Provider concentration

Last 24 hours: kilo 168 (69%), requesty 66 (27%), heli 6, openrouter 2,
anyapi 1. Of 21 configured providers, 5 carried load. The concentration is
rational for latency, but `kilo` is a single point of failure; retain warm
reserves and keep slow providers below interactive tiers.

## Streams and cancellations

- 93 `stream ended with error after first byte` warnings:
  - 84 `context canceled` (client-initiated stop — normal OpenCode behavior);
  - 7 `unexpected EOF`;
  - 2 TCP resets.
- Real upstream breaks after the first byte: **9 / 809 = 1.1%**.
- `bad_tool_json_total`: 0.

The three numbers (log warnings 93, real upstream breaks 9, in-memory
`stream_breaks_total` 4) should be split by cause in a future metric:
`client_cancel`, `upstream_eof`, `upstream_reset`, `idle_timeout`.

## Other observations

- Hot reload: 22 reloads, 6 rejected, 3 skipped. Rejections were caused by
  unknown fields while editing config (`stream_idle_timeout_sec`, `models_url`);
  strict validation worked, but the error should be surfaced more prominently
  in `/stats` and `doctor`.
- Sticky key sources: `header:X-Session-ID` 10, `fingerprint` 7,
  `body:prompt_cache_key` 1. Fingerprint-based pins are sensitive to prefix
  changes from compression plugins; prefer an explicit session header.
- Cooldowns observed: `anyapi` quota exhaustion (429), `heli` rate limits (429);
  `quota_exhausted_total` = 5 in the current process.

## Follow-ups

1. Split stream-break metrics by cause and alert only on upstream causes.
2. Add `client_cancel_ratio` per provider as a passive latency-quality signal.
3. Add optional `max_ttft_sec` per candidate/alias, independent of failover
   deadline, for slow reasoning models.
4. Track `provider_top1_share` and report cold reserves in `doctor`.
5. Expose config reload rejection reason in `/stats`/`doctor`.
6. Add a `librewrap drill` command that exercises the paid reserve → commit path
   and the local tier without waiting for a production incident.

## Reproduction

```powershell
librewrap savings
librewrap quotas
Invoke-RestMethod http://127.0.0.1:8080/stats
Invoke-WebRequest http://127.0.0.1:8080/metrics
```
