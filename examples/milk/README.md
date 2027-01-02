# milk as a frontend, librewrap as the model backend

milk (`scoutme/milk`) routes a cheap/primary agent and an escalation agent while
keeping context in its own TUI. librewrap owns transport, provider pooling,
stickiness and the durable budget ledger.

Point milk's OpenAI-compatible backend at librewrap:

```text
base_url: http://127.0.0.1:8080/v1
api_key:  librewrap-local        # dummy when server.api_key is unset
model:    librewrap/auto         # free -> capped cheap ladder
```

For a deliberate split inside milk:

- primary/cheap role -> `librewrap/free` (zero cost pool)
- escalation role   -> `librewrap/cheap` (named budget cap) or
  `librewrap/premium` (explicit-only direct alias)

Do not use `librewrap/premium` implicitly: it is `explicit_only` and requires a
named budget. Per-request headers supported by milk's HTTP client can add
`X-Librewrap-Exclude-Providers` or `X-Librewrap-Fallback: none` without changing
librewrap config.

See milk's own config documentation for its exact key names; the values above are
the librewrap side of the integration point.
