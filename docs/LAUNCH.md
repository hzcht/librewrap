# Launch checklist

Status as of 2027-01-02: **v0.11.0 released**; launch copy and reviewer
material below are ready. List submissions are tracked in
[`launch/LIST_SUBMISSIONS.md`](launch/LIST_SUBMISSIONS.md).

## Release verification

- Tag: `v0.11.0` on `196f358`; CI and release workflows green.
- Release assets: 11 archives/checksums plus build-provenance attestations.
- Local binary: `cmd/librewrap/main.go` reports `0.11.0`; live `/healthz`
  reports `0.11.0` and `status: ok`.
- Verify an artifact:

```sh
gh attestation verify librewrap_0.11.0_windows_amd64.zip --repo hzcht/librewrap
sha256sum -c checksums.txt
```

## Quickstart and docs

- Entry path: download the release binary for the OS/arch, copy
  `config.example.yaml` to `config.yaml`, add one provider key in `.env` or via
  `keyring:service/account`, run `librewrap doctor`, then `librewrap serve`.
- OpenCode/client recipes: [`examples/README.md`](../examples/README.md).
- RU docs: `README.ru.md` mirrors README metrics, `/healthz`, CLI commands and
  the corrected field-report numbers.
- Social preview source: `docs/launch/social-preview.png` (1280x640); repository
  description and topics are in `docs/launch/GITHUB_METADATA.md`.

## Awesome Go application string

Repository age gate (awesome-go requires at least 5 months) opens around
**2027-05-28**; submit after that date if CI, releases and docs stay green.

```text
- [librewrap](https://github.com/hzcht/librewrap) - Local OpenAI-compatible LLM proxy for coding agents with sticky free-tier failover, explicit paid ladder, hard budget caps and quota tracking.
```

Reviewer response snippets:

- **Affiliation:** "I am the maintainer of librewrap (`hzcht`)."
- **Transport-only boundary:** "`/v1/chat/completions` rewrites only `model`,
  `stream_options.include_usage` and declared `param_dialect`; prompts, SSE and
  tool calls are relayed unchanged and no paid fallback happens implicitly."
- **Money control:** "The durable ledger uses int64 units of 1/10000 currency;
  `on_cap` is explicit (`block` by default), and 402 responses carry
  `Retry-After` until day/month rollover."
- **Security/privacy:** "Keys come from `${ENV}`, `.env` or OS keyring refs;
  schema reflection tests reject body-capable fields in persisted ledger,
  state and recent requests; `gosec`, `govulncheck`, `gitleaks` and `deadcode`
  run in CI."
- **Why free-first:** "Free pools are probed with dated evidence in
  `docs/providers.json`; quota and capability failures fail over with typed
  cooldowns, while paid tiers require explicit aliases and budgets."

## Launch order

1. Keep the `v0.11.0` release and attestations green.
2. Track/respond to list PRs in `docs/launch/LIST_SUBMISSIONS.md` (two open now).
3. Re-submit to gated lists when the repository meets their thresholds
   (awesome-opencode age/stars, awesome-llm-gateways 10 stars,
   awesome-ai-gateways 200 stars, awesome-go age).
4. Publish articles only when explicitly scheduled; factual numbers must come
   from `docs/FIELD_REPORT_*.md` or live `/stats`.
5. Half-year field report (`docs/FIELD_REPORT_2027-06.md`) is tracked as a
   separate task once June 2027 data exists; do not pre-fill future numbers.
