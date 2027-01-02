# Grafana dashboard

Import `librewrap-dashboard.json` into Grafana and select a Prometheus
datasource scraping `GET /metrics` from librewrap (loopback or bearer auth as
with `/stats`). The dashboard covers:

- build/uptime, request and error rates by alias/provider
- global and named budget spend/limits/used ratio
- cached vs fresh prompt tokens, policy blocks (`policy_blocked_total`)
- stream breaks by cause, client-cancel ratio, cancelled cost
- provider quota usage, cooldowns, top-1 concentration and cost

Prometheus scrape example:

```yaml
scrape_configs:
  - job_name: librewrap
    static_configs:
      - targets: ["127.0.0.1:8080"]
    metrics_path: /metrics
```

Keep `/metrics` loopback-only or protect it with `server.api_key`; Grafana needs
network access to the loopback host (or run Grafana with a local agent/proxy).
