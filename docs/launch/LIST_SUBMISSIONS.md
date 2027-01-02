# List submissions

Tracking for external list submissions. Repository facts on 2027-01-02:
`hzcht/librewrap`, MIT, created 2026-12-28, 2 stars at time of writing.
Never mass-submit where the list is a provider directory or the eligibility
gate is not met; re-check gates periodically.

## Submitted

| List | PR | Date | Status | Notes |
| --- | --- | --- | --- | --- |
| [NHTanvir/awesome-ai-gateways](https://github.com/NHTanvir/awesome-ai-gateways) | [#31](https://github.com/NHTanvir/awesome-ai-gateways/pull/31) | 2027-01-02 | open, validate green | `entries/librewrap.toml`; self-hosted-gateway; one file, base `develop`. |
| [cuihuan/awesome-ai-gateway](https://github.com/cuihuan/awesome-ai-gateway) | [#375](https://github.com/cuihuan/awesome-ai-gateway/pull/375) | 2027-01-02 | open | `README.md` + `README.zh-CN.md`; local test suite 365 tests OK. |

## Prepared, gated

| List | Gate | Earliest | Draft |
| --- | --- | --- | --- |
| [awesome-opencode/awesome-opencode](https://github.com/awesome-opencode/awesome-opencode) | >=25 stars, repo >=30 days, OpenCode setup docs | 2027-01-27 | `data/projects/librewrap.yaml` below |
| [ianwieds/awesome-llm-gateways](https://github.com/ianwieds/awesome-llm-gateways) | >=10 stars, maintained, documented | when 10 stars | line below |
| [ai-gateways/awesome-ai-gateways](https://github.com/ai-gateways/awesome-ai-gateways) | >=200 stars for OSS projects | when 200 stars | entry format in CONTRIBUTING |
| [yenanjing/awesome-model-routing](https://github.com/yenanjing/awesome-model-routing) | >=1000 stars | when 1000 stars | table row format |
| [awesome-go](https://github.com/avelino/awesome-go) | repo age >=5 months | ~2027-05-28 | application string in `docs/LAUNCH.md` |

### awesome-opencode draft

```yaml
name: librewrap
repo: https://github.com/hzcht/librewrap
tagline: Local OpenAI-compatible proxy for OpenCode with free-tier failover and budget caps
description: |
  Local single-binary Go proxy that exposes an OpenAI-compatible
  /v1/chat/completions endpoint for OpenCode and other coding agents.

  Features
  - Sticky free-tier pool failover with typed cooldowns and quota tracking
  - Explicit paid ladder with fail-closed budget guard and named budgets
  - Integer-unit ledger (1/10000 currency) with crash reconciliation
  - Per-request provider routing headers and /stats, /metrics endpoints
  - Works with OpenCode V1 and V2 OpenAI-compatible provider config
tags:
  - proxy
  - router
  - failover
  - budget
  - opencode
```

### ianwieds/awesome-llm-gateways draft

Section `Coding agent proxies` (alphabetical):

```markdown
- [librewrap](https://github.com/hzcht/librewrap) - Local Go proxy for coding agents with sticky free-tier failover and hard budget caps.
```

## Not applicable

| List | Reason |
| --- | --- |
| [mvalentsev/awesome-free-ai-coding](https://github.com/mvalentsev/awesome-free-ai-coding) | Lists free API offers and coding agents/CLIs, not local proxies. |
| [mnfst/awesome-free-llm-apis](https://github.com/mnfst/awesome-free-llm-apis) | Provider directory; does not list local routers/proxies. |
| [open-free-llm-api/awesome-freellm-apis](https://github.com/open-free-llm-api/awesome-freellm-apis) | Auto-synced provider directory; PRs only for templates/docs. |
| [nejib1/Free-LLM](https://github.com/nejib1/Free-LLM) | Provider directory + its own router; no third-party proxy listing. |

## Re-check checklist

- Update star count and repository age before each submission.
- Re-run the target repository's validation script/tests locally.
- Disclose maintainership in the PR body; one project per PR.
- Record PR link, date and outcome in the tables above.
