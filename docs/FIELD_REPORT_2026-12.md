# Field report — December 2026

Real OpenCode traffic through librewrap on a Windows desktop, 2026-12-27 23:01
to 2026-12-30 23:21 (+03:00). Source: `data/librewrap.log` (structured JSON),
live `/stats` and `/metrics` of the measured process. No prompts or keys were
logged.

## Request outcomes

| Metric | Value |
|---|---:|
| Completed requests | 1319 |
| HTTP 200 | 1293 (98.0%) |
| HTTP 502 (`upstream_unavailable`) | 15 |
| HTTP 429 (`free_pool_exhausted`) | 9 |
| HTTP 422 | 1 |
| HTTP 400 | 1 |
| Requests needing >1 attempt | 60 |
| Rescued to 200 by failover | 39 |
| Max attempts in one request | 14 |

Daily split:

| Day | Completed | 200 | Errors |
|---|---:|---:|---:|
| 2026-12-27 | 58 | 58 | 0 |
| 2026-12-28 | 492 | 471 | 21 |
| 2026-12-29 | 23 | 21 | 2 |
| 2026-12-30 | 746 | 743 | 3 |

The last measured process (started 2026-12-29 15:23 MSK) completed 753
requests: 750 × 200 (99.6%), 3 × 502; 19 of 20 retried requests were rescued
before the final snapshot, and one request exercised 14 attempts before
succeeding.

## Tokens and cost

- 142.2M prompt tokens and 1.182M completion tokens across successful requests
  (120.3:1 input:output, ~110k prompt tokens per request).
- Actual spend: 0.0156 RUB (one `deepseek-v4-pro` request on Dec 28);
  `unexpected_cost`: 0; silent paid fallback: 0.
- Equivalent spend at deepseek-v4-flash pricing: ~5,130 RUB.
- Equivalent spend at deepseek-v4-pro pricing: ~22,340 RUB.
- `cheap` and `premium` aliases had 0 requests during the measured process; the
  free pool covered the full load.

Because agent traffic is dominated by input tokens, the input price is the tier
cost. The README budget-ladder table uses the measured ~120k input / ~930
output per call instead of a 60k/2k estimate.

## Latency

| Metric | p50 | p90 | p95 | p99 | Max |
|---|---:|---:|---:|---:|---:|
| TTFT (ms, 200 responses) | 1,773 | 4,676 | 6,405 | 21,724 | 183,694 |
| Duration (ms, all completed) | 6,160 | 38,926 | 70,129 | 151,300 | 623,632 |

Average TTFT by provider (successful requests):

| Provider | Avg TTFT |
|---|---:|
| kilo | 2.31 s |
| requesty | 2.79 s |
| zveno | 2.03 s |
| bynara | 2.85 s |
| anyapi | 3.32 s |
| openrouter | 3.75 s |
| heli | 13.75 s |
| googleai | 32.31 s |

## Provider concentration

In the last measured process: kilo 576 (76.8% of 750 successful requests),
requesty 75 (10.0%), bynara 31, openrouter 29, heli 26, zveno 11, anyapi 1,
neuralgate 1. Of 21 configured providers, 8 carried load. The concentration is
rational for latency, but `kilo` is a single point of failure; retain warm
reserves and keep slow providers below interactive tiers.

## Streams and cancellations

- 177 `stream ended with error after first byte` warnings across all measured
  processes:
  - 165 `context canceled` (client-initiated stop — normal OpenCode behavior);
  - 8 `unexpected EOF`;
  - 4 TCP resets.
- Real upstream breaks after the first byte: **12 / 1319 = 0.9%**.
- `bad_tool_json_total`: 1 (one kilo `upstream/solar-mini-4-5-free` response).

The 0.9.2 metrics split these causes: `librewrap_stream_breaks_total{cause=...}`
now separates `client_cancel` from `upstream_eof`, `upstream_reset`,
`idle_timeout`, `write_error` and `other`, while
`librewrap_provider_client_cancel_ratio{provider}` exposes the client-stop rate
per provider separately from real breaks.

## Other observations

- Hot reload history: 23 reloaded, 6 rejected, 3 skipped. Rejections were caused
  by unknown fields while editing config (`stream_idle_timeout_sec`, `models_url`,
  `max_requests_per_day`, `state_file`, `day_boundary`) and an attempted
  `server.state_file` change; strict validation worked. In 0.9.2 reload outcomes
  and the last rejection reason are exposed in `/stats` and `/metrics`.
- Sticky key sources across the log: `header:X-Session-ID` 10, `fingerprint` 7,
  `body:prompt_cache_key` 1. Fingerprint-based pins are sensitive to prefix
  changes from compression plugins; prefer an explicit session header.
- Cooldowns observed: `anyapi` quota exhaustion (429), `heli` rate limits (429),
  `bynara`/`iri` billing blocks (402); `quota_exhausted_total` was 5 in the
  earlier process snapshot.
- Failed attempts in the current process: 73, led by `capability` (18),
  `rate_limited` (18), `quota_exhausted` (14), `upstream_error` (8), `timeout`
  (6) and `billing_blocked` (6).
- Cold candidates in the pool consumed retry budget: `googleai` 0 successes /
  7 errors, `iri` 0/2, `anyapi` 1/14 in the earlier snapshot. `doctor` now
  reports unused pool candidates as `cold_reserve` warnings.

## Follow-ups (implemented in 0.9.2)

1. `librewrap_stream_breaks_total{cause=...}` and `client_cancel_ratio{provider}`.
2. Optional `max_ttft_sec` per alias/pool entry and `strategy: latency`.
3. `provider_top1_share` metric and `/stats` fields; `doctor` cold-reserve
   warnings; reload rejection reason in `/stats` (`last_reload.last_error`) and
   `librewrap_config_reloads_total{result=...}`.
4. `librewrap drill [--tier cheap|local|all]` exercise of paid reserve→commit and
   the keyless local tier, plus `logging.events_file` JSONL event log.

## Reproduction

```powershell
librewrap savings
librewrap quotas
librewrap drill --tier all
Invoke-RestMethod http://127.0.0.1:8080/stats
Invoke-WebRequest http://127.0.0.1:8080/metrics
```
