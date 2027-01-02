# Claude Code

Claude Code speaks the Anthropic Messages dialect, while librewrap deliberately
speaks only the OpenAI Chat Completions dialect (`/v1/chat/completions`).
Protocol translation is an explicit non-goal: see the comparison section in the
root README (`eidoix go-llm-proxy` is a separate product for that niche).

Therefore there is no `ANTHROPIC_BASE_URL` drop-in for librewrap. Use one of:

- **OpenCode** — native setup via `librewrap init --opencode`
- **Aider** — [`../aider/.aider.conf.yml`](../aider/.aider.conf.yml)
- **Continue** — [`../continue/config.yaml`](../continue/config.yaml)
- Any client that accepts a custom OpenAI-compatible base URL
  (`http://127.0.0.1:8080/v1`, model `librewrap/auto`)

If you need Claude Code specifically, run a client-side OpenAI-compatible
bridge in front of librewrap; librewrap itself remains transport-only and keeps
the prompt bytes unchanged.
