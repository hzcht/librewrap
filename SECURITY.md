# Security policy

## Reporting a vulnerability

Do not open a public issue with exploit details, keys, prompts, or raw config
files. Use GitHub's private vulnerability reporting:

https://github.com/hzcht/librewrap/security/advisories/new

Include the affected version/commit, operating system, minimal reproduction and
the impact you observed. Redact all secrets.

## Supported versions

Security fixes target the latest release and `main`.

## Threat model and invariants

- Install only from https://github.com/hzcht/librewrap or its GitHub release
  assets. Mirrors, forks with identical READMEs, and install scripts hosted
  elsewhere are not supported.
- librewrap listens on loopback by default. Binding to a non-loopback address is
  an explicit operator decision.
- Upstream credentials are `${ENV}` references or `keyring:service/account`
  references resolved from the OS credential store (Windows Credential Manager,
  macOS Keychain, Linux `secret-tool`); `.env` remains the fallback. Literal keys
  are rejected at load; logs, `/stats`, `/metrics` and the state file never
  contain keys, prompts or request bodies. Per-key `/stats` counters expose only
  key indices and daily usage, never key values or hashes.
- Official API keys only: librewrap does not route subscription/OAuth sessions,
  shared keys or relay backends.
- `/v1/chat/completions` is transport-only: prompts are not rewritten, no
  decomposition/cache layer is added, and only declared transport fields
  (`model`, `stream_options.include_usage`, `param_dialect`) may be adjusted.
- Non-retryable upstream error bodies are redacted before relay; successful
  responses are never modified.
- No telemetry is sent by librewrap. The optional state file is local JSON and
  contains routing/cooldown metadata only.
- Release artifacts must be verified against `checksums.txt`, and build
  provenance can be checked with
  `gh attestation verify <artifact> --repo hzcht/librewrap`.

## Out of scope

- Secrets committed by a user outside the documented `.gitignore` rules.
- Vulnerabilities in upstream providers or third-party models.
- Prompt-injection behavior of upstream models.
