# Client examples

Copy and adjust the alias names and listen address (`http://127.0.0.1:8080/v1`
by default; this repo's Windows service uses port `18080`). librewrap is
OpenAI-compatible and transport-only; it does not translate Anthropic or other
protocols. When `server.api_key` is unset, any non-empty local dummy key works
for OpenAI clients (`librewrap-local` here). Never put real upstream provider
keys in a client config: they belong in librewrap `${ENV}`/keyring references.

| Client | Path | Notes |
|---|---|---|
| OpenCode | [`opencode/opencode.jsonc`](opencode/opencode.jsonc) | `librewrap init --opencode` generates the same provider block |
| Aider | [`aider/.aider.conf.yml`](aider/.aider.conf.yml) | OpenAI-compatible base URL |
| Continue / Cursor | [`continue/config.yaml`](continue/config.yaml), [`cursor/README.md`](cursor/README.md) | Continue config or Cursor OpenAI base-URL override |
| milk | [`milk/README.md`](milk/README.md) | Point milk's primary backend at `librewrap/auto` |
| Local floor | [`local-ollama/README.md`](local-ollama/README.md) | Ollama/LM Studio snippet for `librewrap/local` |
| Claude Code | [`claude-code/README.md`](claude-code/README.md) | Anthropic dialect is intentionally not translated |
| Grafana | [`grafana/`](grafana/README.md) | Prometheus dashboard JSON for `/metrics` |

Session stickiness: do not reuse one static `X-Session-ID` across independent
sessions; OpenCode and Continue usually derive a conversation fingerprint.
For per-request debugging you can add `X-Librewrap-Exclude-Providers: heli` or
`X-Librewrap-Fallback: none` headers.
