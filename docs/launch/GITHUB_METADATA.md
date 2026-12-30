# GitHub metadata and launch checklist

Applied 2026-12-30: description, the 20 topics below and Discussions are enabled
via the GitHub API. `docs/launch/social-preview.png` (1280×640) is generated and
ready to upload in Settings → General → Social preview.

Apply the remaining settings in the repository UI or with a token that has admin
permissions. Do not put tokens in files or shell history.

## Description

```text
Local OpenAI-compatible LLM proxy & router for OpenCode. Free-tier failover, capped budget guard (free -> cheap -> premium), sticky sessions, quota tracking. Single Go binary, no Docker. LiteLLM alternative for local devs.
```

## Topics

```text
llm
llm-proxy
llm-router
llm-gateway
openai-compatible
opencode
failover
rate-limit
budget
cost-control
go
golang
single-binary
self-hosted
free-tier
litellm-alternative
deepseek
openrouter
local-first
ai-tools
```

## Settings to enable manually

- Discussions: enabled (GraphQL `hasDiscussionsEnabled: true`).
- Social preview: upload `docs/launch/social-preview.png` (1280x640) in Settings → General.
- Homepage: keep empty until a docs site exists, or point to the repository.
- Releases: `v0.9.1` includes macOS and installer assets.
- Actions: confirm `ci.yml` and `release.yml` are enabled.

## API examples

The API calls below require `GITHUB_TOKEN` with repo admin scope. Run them only
from a trusted shell; do not save the token in the repository.

PowerShell:

```powershell
$headers = @{ Authorization = "Bearer $env:GITHUB_TOKEN"; Accept = "application/vnd.github+json" }
$body = @{
  description = "Local OpenAI-compatible LLM proxy & router for OpenCode. Free-tier failover, capped budget guard (free -> cheap -> premium), sticky sessions, quota tracking. Single Go binary, no Docker. LiteLLM alternative for local devs."
  topics = @("llm","llm-proxy","llm-router","llm-gateway","openai-compatible","opencode","failover","rate-limit","budget","cost-control","go","golang","single-binary","self-hosted","free-tier","litellm-alternative","deepseek","openrouter","local-first","ai-tools")
} | ConvertTo-Json
Invoke-RestMethod -Method Patch -Uri "https://api.github.com/repos/hzcht/librewrap" -Headers $headers -Body $body -ContentType "application/json"
```

Discussions cannot be enabled through the repository PATCH endpoint; enable it
in Settings -> Features -> Discussions.

## Launch order

1. Add topics, description, Discussions, issue templates and SECURITY.md.
2. Tag the next commit and publish release binaries + checksums.
3. Rewrite the quickstart to "download binary -> one key -> first 200 in < 2 min".
4. Add a 20-second demo GIF and a field-report section with real numbers.
5. Publish the RU Habr article and EN Show HN/dev.to post.
6. Submit to awesome lists and provider catalog lists after the first release.
