# Local floor (Ollama / LM Studio / llama.cpp)

A loopback OpenAI-compatible runtime is a zero-cost local tier. Wire it as a
provider and an explicit direct alias in `config.yaml` (never add it to a free
pool automatically):

```yaml
providers:
  ollama:
    base_url: "http://127.0.0.1:11434/v1"
    runtime: "ollama"
    models:
      qwen2.5-coder:7b:
        upstream_name: "qwen2.5-coder:7b"
        cost_per_1m_input: 0.0
        cost_per_1m_output: 0.0
        context_window: 32768
        max_output_tokens: 8192
        supports_tools: true
aliases:
  librewrap/local:
    type: "direct"
    provider: "ollama"
    model: "qwen2.5-coder:7b"
    budget_guard_enforced: false
    fallback_policy:
      enabled: false
```

For LM Studio use `base_url: "http://127.0.0.1:1234/v1"` and
`runtime: "lmstudio"`. Loopback providers may omit `api_key`.

Check the floor:

```bash
librewrap doctor
librewrap drill --tier local
```

When free pools are exhausted and the cheap cap is near its limit, route
ideation/summarization to `librewrap/local` explicitly (or use it as a tier in
an explicit ladder). `doctor` reports configured local providers as an available
0-cost floor; `drill --tier local` exercises the loopback path end to end.
