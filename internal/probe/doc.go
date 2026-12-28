// Package probe runs manual, zero-cost liveness checks against configured
// OpenAI-compatible models.
//
// REQ-PROBE-001: Run sends one minimal non-streaming chat completion to every
// configured zero-cost provider/model, sorted by provider and model. Paid models
// are skipped so probing never spends money or bypasses the Budget Guard; results
// include status, HTTP status, latency and error.
// REQ-PROBE-002: probe is CLI-only and outside the gateway request path; it never
// mutates config, the budget ledger or routing state.
// REQ-PROBE-003: RunWithOptions supports --tools (realistic tool schemas with
// JSON-validated tool call arguments) and --stream (SSE with include_usage and
// TTFT measurement); the zero Options value preserves the minimal ping probe.
package probe
