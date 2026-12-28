# librewrap

[English](README.md) | **Русский**

Локальный OpenAI-совместимый прокси для OpenCode и любого OpenAI-клиента, один
Go-бинарник. Zero-cost пулы с равномерной балансировкой, failover, sticky-сессиями
и обработкой квот; платные direct-алиасы — за постоянным Budget Guard. Transport-only:
переписываются только `model` и `stream_options.include_usage`.

```mermaid
flowchart LR
    C[OpenCode / клиент] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> A{Алиас}
    A -->|pool| S[Выбор: sticky-пин → фильтр возможностей →<br/>health/cooldowns → лимиты → стратегия]
    S --> U[Запрос к upstream]
    U -->|2xx / первый SSE-чанк| R[Ретрансляция<br/>usage, TTFT, sticky-пин]
    U -->|ошибка до первого байта| F{Повторяемая?}
    F -->|да| S
    F -->|нет| E[Ответ upstream как есть]
    A -->|direct paid| B[Budget Guard: резерв] --> P[Платный upstream] --> L[(usage.json ledger)]
    LW <--> ST[(опциональный state file)]
```

```mermaid
sequenceDiagram
    participant C as Клиент
    participant W as librewrap
    participant A as Кандидат A
    participant B as Кандидат B
    C->>W: chat completion
    W->>A: попытка (failover_deadline_sec)
    A-->>W: 429 квота / 5xx / timeout
    Note over W: cooldown кандидата, provider-wide при квоте или 401/403
    Note over W: другие провайдеры пробуются первыми
    W->>B: следующий кандидат
    B-->>W: 200 + первый SSE data-чанк
    W-->>C: поток (stream_idle_timeout_sec после первого байта)
    Note over W,C: после первого байта failover нет
    Note over W,C: 2 не-клиентских обрыва за 10 минут охлаждают кандидата
```

## Быстрый старт

```powershell
Copy-Item config.example.yaml config.yaml   # gitignored; правьте провайдеров/алиасы
# Ключи — в .env или переменные окружения: OPENROUTER_API_KEY=..., ANYAPI_API_KEY=...
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run
go run ./cmd/librewrap --config config.yaml --env-file .env
```

| Команда | Назначение |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Проверка zero-cost моделей; платные пропускаются |
| `librewrap doctor [--json]` | Read-only проверка конфига, провайдеров, бюджета, OpenCode |
| `librewrap opencode-config` | Печатает блок `providers.librewrap` для `opencode.jsonc` |
| `librewrap stop` / `restart` | Graceful stop или detached restart через PID-файл |
| `--stats` | JSON бюджетного ledger |

## Подключение OpenCode

Выполните `librewrap opencode-config` и вставьте блок `providers.librewrap` в
`~/.config/opencode/opencode.jsonc`. Модели (`librewrap/<key>`) и лимиты выводятся
из конфига; `apiKey` — заглушка, если не задан `server.api_key`; реальные секреты
не встраиваются. `doctor` сверяет этот блок с загруженным конфигом. Не задавайте
статический `X-Session-ID`: sticky использует `prompt_cache_key`/`user`/`metadata`
или отпечаток диалога.

## Поведение

- **Transport-only.** Переписываются только `model` и `stream_options.include_usage`;
  без переписывания промптов, обрезки, кэша ответов и декомпозиции задач.
- **Zero-cost пулы.** Платные модели запрещены в пулах; только `direct`-алиас с
  `budget_guard_enforced: true`. Платного fallback нет.
- **Failover.** Только до первого значимого SSE `data:` чанка и до записи клиенту;
  ограничен `failover_deadline_sec` (45 с). После первого байта ошибки передаются
  как есть; простой потока закрывается через `stream_idle_timeout_sec` (90 с).
- **Выбор кандидата.** `balanced` (в примере по умолчанию): внутри приоритета —
  меньше всего попыток за UTC-сутки у провайдера, затем у модели; sticky-пин первым.
  Также `round_robin` и `priority`.
- **Health и квоты.** 429/5xx/capability/timeout открывают cooldown кандидата
  (`rate_limited`, `timeout`, `capability`, `upstream_error`); quota-ошибки —
  provider-wide `quota_exhausted` до reset (≤7 суток); 401/403 с одним ключом —
  provider-wide `key_invalid`. Проактивные `max_requests_per_minute`/`_per_day`
  защищают free tier; исчерпанный пул возвращает 429 `free_pool_exhausted` с
  `Retry-After`, без платного fallback.
- **Sticky-сессии.** Заголовок → `prompt_cache_key`/`user` →
  `metadata.session_id`/`conversation_id` → отпечаток диалога с учётом компакции →
  хэш клиента. Пин переходит на модель, которая реально ответила.
- **Budget Guard.** Резерв верхней оценки до платного вызова, коммит фактического
  `usage.cost` (при `trust_usage_cost: true`) или оценки; ledger `usage.json`
  заменяется атомарно под мьютексом. Валюты провайдеров равны `budget_guard.currency`.
- **Маршрутизация и лимиты.** Ротация ключей (`api_keys` `${ENV}`), `max_in_flight`
  на провайдера, явный `proxy.url`/`proxy_url` (http/https/socks5/direct/env).
- **Опциональное состояние.** `server.state_file` сохраняет счётчики `balanced`,
  окна proactive-квот, активные cooldown'ы и stream-break во время рестарта; без
  ключей, промптов и sticky-хэшей. Битый файл игнорируется.

## HTTP API

| Путь | Поведение |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"...","started_at":"..."}` |
| `GET /v1/models` | Алиасы с `context_length` / `max_output_tokens` |
| `POST /v1/chat/completions` | Прозрачный JSON, поддерживается SSE |
| `GET /stats` | Счётчики, cooldown'ы, лимиты провайдеров, последние 50 запросов; loopback или bearer |
| `POST /admin/reload` | Перечитать `.env` и конфиг, атомарная замена; то же правило доступа |
| `POST /admin/shutdown` | Graceful shutdown; то же правило доступа |

Ошибки в OpenAI-конверте: 400 `invalid_json`/`invalid_body`/`context_length_exceeded`/
`no_tools_capable_model`, 401 `invalid_api_key`, 402 `payment_required`, 403
`forbidden`, 404 `model_not_found`, 429 `free_pool_exhausted`, 502
`upstream_unavailable`; прочие неретраемые ошибки upstream передаются как есть.
Заголовки ответа: `X-Request-ID`, `X-Librewrap-Provider/Model/Attempts/Cost`
(резервная оценка), `X-Librewrap-TTFT-Ms`.

## Документация

- [`docs/ARCH.md`](docs/ARCH.md) — границы, поток запроса, инварианты, таблица отказов
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — структура, тесты, гейт, расширение
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — проверенные провайдеры, лимиты, цены
- [`CHANGELOG.md`](CHANGELOG.md) — история версий
- [`config.example.yaml`](config.example.yaml) — полная схема конфигурации

```powershell
gofumpt -l .        # должен быть пустым
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```

Вне scope: автообнаружение моделей, кэш ответов, web UI, Prometheus, Windows Service,
не-OpenAI диалекты upstream. `tokens.txt`, `config.yaml`, `.env` и `data/` в `.gitignore`.
