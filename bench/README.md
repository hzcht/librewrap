# Benchmarks

Reproducible stdlib-only harness with an `httptest` fake upstream. No external
services, keys or network are required.

## What is measured

- `TestLoadMatrix` (`BENCH_LOAD=1`): scenario x VU matrix with RPS, p50/p99
  latency and process memory. Scenarios: `healthy` (200 JSON), `429` (rate
  limited), `stall` (upstream never sends the first token; proxy first-token
  timeout is 1s) and `mid-break` (streaming upstream closes after the first SSE
  chunk).
- `BenchmarkDirectUpstream` and `BenchmarkProxyOverhead`: HTTP round-trip cost
  of a minimal non-stream chat request directly to the fake upstream and through
  the proxy. The difference is end-to-end proxy overhead, including one extra
  loopback HTTP hop (the proxy -> upstream client) and JSON/SSE handling.

`pool_health` is disabled in the bench config so repeated 429/mid-break requests
always reach the fake upstream instead of short-circuiting on cooldowns.

## Commands

```bash
# fast microbenchmarks
go test ./bench -run '^$' -bench Benchmark -benchmem -benchtime=1s -count=1

# full VU -> RPS/p50/p99/RSS matrix (skipped by default)
BENCH_LOAD=1 go test ./bench -run TestLoadMatrix -count=1 -v
```

## Snapshot (Linux/WSL2, amd64, loopback)

Host CPU: Intel Xeon E5-2630 @ 2.30GHz. Memory is RSS from
`/proc/self/statm` (Windows builds fall back to Go runtime `Sys` MB).

| Scenario | VU | RPS | p50 ms | p99 ms | RSS MB |
|---|---:|---:|---:|---:|---:|
| healthy | 1 | 1014.0 | 0.87 | 3.95 | 12.2 |
| healthy | 4 | 1128.1 | 1.52 | 87.52 | 13.6 |
| healthy | 16 | 1070.8 | 9.44 | 71.61 | 14.9 |
| 429 | 1 | 1233.4 | 0.76 | 1.54 | 14.6 |
| 429 | 4 | 945.1 | 2.36 | 22.78 | 14.8 |
| 429 | 16 | 1512.8 | 8.84 | 25.85 | 15.9 |
| stall | 1 | 1.0 | 1002.17 | 1002.52 | 15.2 |
| stall | 4 | 4.0 | 1004.27 | 1004.47 | 15.3 |
| stall | 16 | 4.0 | 1003.75 | 1003.89 | 15.5 |
| mid-break | 1 | 1028.1 | 0.86 | 2.30 | 15.2 |
| mid-break | 4 | 1455.6 | 2.25 | 11.15 | 15.6 |
| mid-break | 16 | 975.5 | 13.33 | 39.27 | 16.9 |

`stall` uses 4 requests per cell (the 1s timeout dominates); the other cells use
200 healthy, 120 rate-limited and 80 mid-break requests.

## Proxy overhead

Linux/WSL2, `-benchtime=1s`:

| Benchmark | ns/op | µs/op | B/op | allocs/op |
|---|---:|---:|---:|---:|
| direct upstream | 259277 | 259.3 | 7669 | 85 |
| through proxy | 654371 | 654.4 | 22555 | 278 |
| **delta (proxy overhead)** | **395094** | **395.1** | **14886** | **193** |

Caveats: loopback only, one fake provider, small non-stream requests, no TLS,
no auth, sequential `b.N` microbenchmarks; treat the numbers as relative
overhead, not a capacity guarantee. Re-run on your host before quoting them.
