# librewrap

[English](README.md) | **Русский**

Локальный прокси с OpenAI-совместимым API для OpenCode и любого другого клиента
OpenAI; поставляется одним исполняемым файлом на Go. Пулы бесплатных моделей
(zero-cost) поддерживают балансировку по загрузке, переключение при сбоях,
привязку сессии и соблюдение квот. Платные алиасы `direct` проходят через Budget
Guard с постоянным учётом расходов. Содержание запроса не изменяется: переписываются
только поля `model` и `stream_options.include_usage`.

```mermaid
flowchart LR
    C[OpenCode / клиент] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> A{Тип алиаса}
    A -->|пул| S[Выбор кандидата:<br/>привязка сессии → фильтр возможностей →<br/>состояние и квоты → стратегия]
    S --> U[Запрос к провайдеру]
    U -->|2xx / первый чанк SSE| R[Передача ответа<br/>usage, TTFT, привязка к модели]
    U -->|ошибка до первого байта| F{Повторить запрос?}
    F -->|да| S
    F -->|нет| E[Передача ошибки без изменений]
    A -->|direct: платный| B[Budget Guard: резерв] --> P[Платный провайдер] --> L[(usage.json: учёт расходов)]
    LW <--> ST[(необязательный файл состояния)]
```

```mermaid
sequenceDiagram
    participant C as Клиент
    participant W as librewrap
    participant A as Кандидат A
    participant B as Кандидат B
    C->>W: POST /v1/chat/completions
    W->>A: попытка в пределах failover_deadline_sec
    A-->>W: 429 (квота) / 5xx / тайм-аут
    Note over W: период cooldown для кандидата
    Note over W: при квоте или 401/403 — cooldown всего провайдера
    Note over W: сначала пробуются другие провайдеры
    W->>B: следующий кандидат
    B-->>W: 200 и первый чанк SSE data
    W-->>C: поток закрывается при простое дольше stream_idle_timeout_sec
    Note over W,C: после первого байта переключения нет
    Note over W,C: два обрыва не по инициативе клиента за 10 минут переводят кандидата в cooldown
```

## Быстрый старт

```powershell
Copy-Item config.example.yaml config.yaml   # локальный файл вне Git; укажите провайдеров и алиасы
# Ключи хранятся в .env или в переменных окружения: OPENROUTER_API_KEY=..., ANYAPI_API_KEY=...
go run ./cmd/librewrap --config config.yaml --env-file .env --dry-run
go run ./cmd/librewrap --config config.yaml --env-file .env
```

| Команда | Назначение |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Проверка бесплатных моделей; платные не вызываются |
| `librewrap doctor [--json]` | Проверка конфигурации, провайдеров, бюджета и OpenCode без запросов к моделям |
| `librewrap opencode-config` | Вывод блока `providers.librewrap` для `opencode.jsonc` |
| `librewrap stop` / `restart` | Корректная остановка или перезапуск в отдельном процессе через PID-файл |
| `--stats` | Вывод учёта расходов в формате JSON |

## Подключение OpenCode

Выполните `librewrap opencode-config` и добавьте блок `providers.librewrap` в
`~/.config/opencode/opencode.jsonc`. Идентификаторы моделей (`librewrap/<key>`) и
лимиты формируются по конфигурации; если `server.api_key` не задан, поле `apiKey`
получает фиктивное значение, настоящие ключи в блок не попадают. `doctor` сверяет
этот блок с загруженной конфигурацией. Не используйте один и тот же статический
`X-Session-ID` для всех сессий: ключ привязки берётся из заголовка `sticky.header`
(`X-Session-ID` по умолчанию), полей запроса или отпечатка диалога.

## Поведение

- **Только транспорт.** Переписываются только поля `model` и
  `stream_options.include_usage`; промпты не редактируются, контекст не обрезается,
  ответы не кэшируются, задачи не разбиваются.
- **Пулы бесплатных моделей.** Платные модели в пулы не допускаются: для них
  требуется алиас `direct` с `budget_guard_enforced: true`. Переключения на платную
  модель нет.
- **Переключение при сбое (failover).** Допускается только до первого значимого
  чанка SSE `data:` и до начала передачи ответа клиенту, в пределах
  `failover_deadline_sec` (45 с). После первого байта ошибки провайдера передаются
  без изменений; при простое поток закрывается через `stream_idle_timeout_sec` (90 с).
- **Выбор кандидата.** В стратегии `balanced` (по умолчанию в `config.example.yaml`)
  первой проверяется закреплённая за сессией модель; остальные кандидаты в пределах
  одного уровня приоритета упорядочиваются по числу попыток за текущие UTC-сутки:
  сначала у провайдера, затем у модели. Доступны также `round_robin` и `priority`.
- **Состояние провайдеров и квоты.** Ошибки 429, 5xx, отсутствие нужных возможностей
  и тайм-аут переводят кандидата в cooldown (`rate_limited`, `timeout`, `capability`,
  `upstream_error`). При ошибке квоты cooldown `quota_exhausted` действует на весь
  провайдер до сброса квоты (не более 7 суток). При 401/403 с единственным ключом
  весь провайдер переводится в `key_invalid`. Упреждающие ограничения
  `max_requests_per_minute` и `max_requests_per_day` защищают бесплатные тарифы;
  при исчерпании пул возвращает 429 `free_pool_exhausted` с заголовком `Retry-After`.
- **Привязка сессии (sticky).** Источник ключа: заголовок `sticky.header` →
  `prompt_cache_key`/`user` → `metadata.session_id`/`conversation_id` → отпечаток
  диалога с учётом сжатия истории → хэш клиента. Привязка закрепляется за моделью,
  которая фактически ответила.
- **Budget Guard.** Перед платным вызовом резервируется верхняя оценка стоимости;
  после ответа резерв заменяется фактическим `usage.cost` (при
  `trust_usage_cost: true`) или расчётной оценкой. Файл учёта `usage.json`
  перезаписывается атомарно под мьютексом. Валюта всех провайдеров должна совпадать
  с `budget_guard.currency`.
- **Маршрутизация и ограничения.** Поддерживаются ротация ключей из `api_keys`
  (только ссылки `${ENV}`), ограничение одновременных запросов `max_in_flight` для
  каждого провайдера и явно заданный прокси `proxy.url`/`proxy_url` (`http`, `https`,
  `socks5`, `direct`, `env`).
- **Файл состояния (необязательно).** Если задан `server.state_file`, между
  перезапусками сохраняются счётчики стратегии `balanced`, окна локальных квот,
  действующие периоды cooldown и отметки обрывов потока. Ключи, промпты и хэши
  привязки сессий в файл не попадают; повреждённый файл игнорируется.

## HTTP API

| Путь | Поведение |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"...","started_at":"..."}` |
| `GET /v1/models` | Список алиасов с полями `context_length` и `max_output_tokens` |
| `POST /v1/chat/completions` | Прозрачная передача JSON; поддерживается потоковый режим SSE |
| `GET /stats` | Счётчики, периоды cooldown, лимиты провайдеров, последние 50 запросов; доступ с loopback-адреса или по bearer-токену |
| `POST /admin/reload` | Повторно прочитать `.env` и конфигурацию и атомарно применить их; доступ по тому же правилу |
| `POST /admin/shutdown` | Корректное завершение работы; доступ по тому же правилу |

Ошибки возвращаются в формате ошибок OpenAI API
(`{"error": {"message": "...", "type": "...", "code": "..."}}`): 400
`invalid_json`/`invalid_body`/`context_length_exceeded`/`no_tools_capable_model`,
401 `invalid_api_key`, 402 `payment_required`, 403 `forbidden`, 404
`model_not_found`, 429 `free_pool_exhausted`, 502 `upstream_unavailable`. Другие
неповторяемые ошибки провайдера передаются без изменений. Ответы содержат заголовки
`X-Request-ID`, `X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
`X-Librewrap-Cost` (зарезервированная оценка стоимости) и `X-Librewrap-TTFT-Ms`.

## Документация

- [`docs/ARCH.md`](docs/ARCH.md) — границы ответственности, поток запроса, инварианты, таблица отказов
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — структура проекта, тесты, проверки перед релизом, руководство по расширению
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — проверенные провайдеры, лимиты, цены
- [`CHANGELOG.md`](CHANGELOG.md) — история версий
- [`config.example.yaml`](config.example.yaml) — полная схема конфигурации

```powershell
gofumpt -l .        # вывод команды должен быть пустым
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```
