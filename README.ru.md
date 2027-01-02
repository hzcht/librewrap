# librewrap

**Бесплатные лимиты заканчиваются посреди сессии. librewrap сохраняет сессию.**

[English](README.md) | **Русский**

[![CI](https://github.com/hzcht/librewrap/actions/workflows/ci.yml/badge.svg)](https://github.com/hzcht/librewrap/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/hzcht/librewrap.svg)](https://pkg.go.dev/github.com/hzcht/librewrap)
[![Coverage](https://codecov.io/gh/hzcht/librewrap/branch/main/graph/badge.svg)](https://app.codecov.io/gh/hzcht/librewrap)
[![Лицензия: MIT](https://img.shields.io/github/license/hzcht/librewrap)](LICENSE)
[![Версия Go](https://img.shields.io/github/go-mod/go-version/hzcht/librewrap)](go.mod)
[![Последний релиз](https://img.shields.io/github/v/release/hzcht/librewrap)](https://github.com/hzcht/librewrap/releases)

Локальный шлюз с OpenAI-совместимым API для OpenCode и любого клиента OpenAI,
поставляется одним бинарником Go. Маршрутизирует запросы по бесплатным пулам,
переключает кандидатов до первого байта, явно эскалирует на ограниченный по
бюджету дешёвый тир и никогда не тратит деньги молча.

```mermaid
flowchart LR
    C[OpenCode / клиент] -->|POST /v1/chat/completions| LW[librewrap]
    LW --> R{Тип алиаса}
    R -->|пул| P[Выбор в бесплатном пуле<br/>привязка → возможности → контекст → квоты → стратегия]
    P --> U[Запрос к провайдеру]
    U -->|2xx / первый чанк SSE| OK[Передача ответа<br/>usage, TTFT, привязка к модели]
    U -->|ошибка до первого байта| F{Повторить?}
    F -->|да| P
    F -->|нет| E[Ошибка или эскалация]
    R -->|лестница| L{free → cheap<br/>premium запрещён}
    L --> P
    L -->|пул исчерпан / пробел| B[Budget Guard: резерв<br/>именованный бюджет, pending]
    B --> CH[Платный тир cheap]
    R -->|direct paid| B2[Budget Guard: резерв] --> PR[Платный провайдер]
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
    A-->>W: 429 квота / 5xx / тайм-аут
    Note over W: cooldown кандидата
    Note over W: cooldown всего провайдера при квоте или 401/403
    Note over W: сначала пробуются другие провайдеры
    W->>B: следующий кандидат
    B-->>W: 200 и первый чанк SSE data
    W-->>C: передача потока
    Note over W,C: после первого байта нет ни failover, ни эскалации
```

## Что это и чем это не является

| Это | Это не |
|---|---|
| Страховка от лимитов: failover по пулам до первого байта | Агрегатор «бесплатный AI навсегда»: free tier — 5–50 запросов в сутки |
| Контролёр бюджета: именованные бюджеты, ledger reserve → commit, жёсткие капы | Оркестратор: без DAG, декомпозиции и переписывания промптов |
| Одна локальная точка входа для всех алиасов и клиентов | Облачный прокси; ключи и промпты остаются на вашей машине |

Граница доверия: **только официальные API-ключи** — без маршрутизации
подписок/OAuth, общих ключей и relay-бэкендов. Три вещи, которых нет у
free-only роутеров: durable ledger бюджета, явная платная лестница и
OpenCode-native настройка.

## Сравнение

| Проект | Формат | Failover free-тиров | Платный бюджет-лестница | Настройка OpenCode | Примечания |
|---|---|---|---|---|---|
| **librewrap** | локальный Go-бинарник | да, до первого байта | да, именованные бюджеты + явный premium | `init --opencode` | transport-only, RU/CIS-провайдеры, sticky-сессии |
| [free-llm-proxy-router](https://github.com/kaiser-data/free-llm-proxy-router) | локальный Go-бинарник | да | нет, только free | обычный OpenAI endpoint | автодискавери, готовые бинарники, большой каталог free-моделей |
| [LiteLLM](https://github.com/BerriAI/litellm) | Python-шлюз | зависит от провайдера | бюджеты/virtual keys | обычный OpenAI endpoint | широкая поддержка провайдеров, тяжелее |
| [new-api](https://github.com/QuantumNous/new-api) | self-hosted веб-шлюз | зависит от провайдера | квоты/кредиты | обычный OpenAI endpoint | веб-интерфейс и мультипользовательский режим |
| [OpenRouter](https://openrouter.ai) | облачный API | бесплатные модели | кредиты | обычный OpenAI endpoint | облачный сервис, не локальный |

## Лестница бюджетов

Бесплатный пул — подушка безопасности. Flash-класс — рабочая лошадка. Pro — скальпель.

| Тир | Пример | Цена вызова* | Сессия из 20 вызовов | Роль |
|---|---|---|---|---|
| `librewrap/free` | пул бесплатных моделей | 0 ₽ (5–50 запросов/сутки на провайдера) | рвётся при исчерпании квоты | подушка |
| `librewrap/cheap` | qwen3.7-flash | ~0,43 ₽ | ~8,6 ₽ | рабочая лошадка |
| `librewrap/premium` | deepseek-v4-pro | ~18,7 ₽ | ~373 ₽ | синтез, сложный разбор |

\* по измеренному трафику: ~120k входных / ~930 выходных токенов на вызов,
цены RedMadRouter из `config.example.yaml`. Агентский трафик сильно перекошен
во вход (88:1 вход:выход в полевом отчёте), поэтому стоимость тира определяет вход.

`librewrap/auto` — лестница: сначала бесплатный пул, затем `cheap` со своим
суточным капом (`budgets.cheap.daily_limit`, по умолчанию 30 ₽ ≈ 3,5 тяжёлых сессии).
`premium` помечен `explicit_only: true` и никогда не выбирается молча. При
исчерпании всех тиров возвращается честный 429 с `Retry-After`/`X-Librewrap-Next-Reset`
(когда известен сброс); тир, упёршийся в бюджет, останавливает лестницу с 402
`budget_exhausted`.

## Полевой отчёт — 6 дней реального трафика OpenCode (27 декабря 2026 – 2 января 2027)

2444 завершённых запроса через прокси, 21 провайдер настроен, 13 несут нагрузку.
Первые три дня прошли почти бесплатно (98,0%, 0,016 ₽); после
исчерпания бесплатных пулов включилась явная лестница cheap.

| Метрика | Значение |
|---|---|
| Успешность | **97,8%** (2390 × 200) |
| Спасено failover’ом до первого байта | **65 запросов** (до 14 попыток) |
| Prompt-токенов обслужено на бесплатных тирах | **253,7 млн** (~110,7k на запрос, 178,5:1 вход:выход) |
| Платная эскалация cheap | 160 запросов, 11,0 млн prompt + 67k completion токенов |
| Фактические траты | **47,70 ₽** (0,016 ₽ первые 3 дня + 47,68 ₽ в v0.9.3; сумма логов сходится) · unexpected_cost: 0 · silent paid fallback: 0 |
| Эквивалент по цене deepseek-v4-flash | ~9 330 ₽ |
| Эквивалент по цене deepseek-v4-pro | ~41 500 ₽ |
| Реальные обрывы потока после первого байта | **12 / 2444 = 0,5%** (0 в процессе v0.9.3) |
| Отмены клиентом | 330 в логе; 74 в v0.9.3 (обычное поведение OpenCode, не сбои) |
| Битый JSON tool-call / delta | 1 исторически; **0 / 0** в v0.9.3 |
| TTFT p50 / p95 | 1,43 с / 5,53 с (v0.9.3: 1,30 с / 8,61 с) |

Кадр v0.9.3 (20,9 ч, 311 запросов, 284 × 200 = 91,3%) показывает новую
реальность: бесплатные пулы в основном иссякли (`kilo` 0/8, `tokenharbor` 0/19,
`anyapi` 0/14, `openrouter` 0/6), поэтому `redmadrouter/qwen3.7-flash` вынес
159 успешных запросов (56,0%) за 47,68 ₽, а в ошибках — 18 × 429, 5 × 502 и
4 × 402 `budget_exhausted` из-за дневного капа cheap 30 ₽. Budget Guard
остался fail-closed (0 unexpected cost, 4 отказа по резерву до фактического
капа), 20,9 млн prompt-токенов (83,2%) — попадания в кэш, а 74 отмены клиентом
— обычные остановки OpenCode против 0 реальных обрывов потока. Вывод: узкое
место теперь — ёмкость бесплатных тиров; тёплые резервы и явная ограниченная
лестница cheap важнее дополнительных ретраев.

*Цифры из структурированных JSON-логов и живых `/stats`/`/metrics`; промпты и
ключи не логировались. Подробнее:
[`docs/FIELD_REPORT_2027-01.md`](docs/FIELD_REPORT_2027-01.md) (накопительно) и
[`docs/FIELD_REPORT_2026-12.md`](docs/FIELD_REPORT_2026-12.md) (первые 3 дня).*

## Релизы

Собранные бинарники публикуются на странице [Releases](https://github.com/hzcht/librewrap/releases):

- Windows: x64 (`amd64`), x32 (`386`), ARM64
- Linux: x64 (`amd64`), x32 (`386`), ARM64, ARMv6, ARMv7
- macOS: x64 (`amd64`), ARM64

К каждому релизу прилагается `checksums.txt`.

## Быстрый старт

Установите последний бинарник (с проверкой checksum):

Windows PowerShell:

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/hzcht/librewrap/main/install.ps1 -OutFile install.ps1
.\install.ps1
```

Linux/macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/hzcht/librewrap/main/install.sh | sh
```

После установки откройте новый терминал или запустите бинарник по напечатанному пути.

### Первый запрос меньше чем за две минуты

```powershell
$env:OPENROUTER_API_KEY="..."          # PowerShell
# export OPENROUTER_API_KEY="..."       # bash
Copy-Item presets/minimal.yaml config.yaml
librewrap --config config.yaml --dry-run
librewrap --config config.yaml
librewrap init --opencode
```

`presets/minimal.yaml` — минимальный пресет на один ключ OpenRouter и только
бесплатные модели; его алиас `librewrap/auto` является бесплатным пулом. Полный
список провайдеров — в `config.example.yaml`. Выберите `librewrap/auto` в OpenCode
или направьте любой OpenAI-клиент на `http://127.0.0.1:8080/v1`.

Сборка из исходников:

```powershell
go install github.com/hzcht/librewrap/cmd/librewrap@latest
```

| Команда | Назначение |
|---|---|
| `librewrap probe [--tools] [--stream] [--json]` | Проверка бесплатных моделей; платные не вызываются |
| `librewrap doctor [--json]` | Проверка конфигурации, провайдеров, бюджета, OpenCode и обхода через модель по умолчанию |
| `librewrap opencode-config` | Вывод блока `providers.librewrap` для `opencode.jsonc` |
| `librewrap init --opencode [--opencode-path path] [--dry-run]` | Объединить `providers.librewrap` и модель по умолчанию с `opencode.jsonc` (комментарии сохраняются, создаётся бэкап) |
| `librewrap migrate-budgets [--dry-run]` | Перевести legacy-алиасы с `budget_guard_enforced` без named budget на durable named budgets; создаёт бэкап конфига |
| `librewrap estimate --file request.json [--alias librewrap/auto] [--all-tiers]` | Оценка стоимости по алиасу/тиру без вызова провайдера; `--all-tiers` показывает все алиасы и тиры лестниц |
| `librewrap route --file request.json [--json]` | Read-only предпросмотр маршрута: sticky-источник, тиры, живые кандидаты, capability-gap, проверка бюджета и `cold_prefix_penalty` без вызова upstream |
| `librewrap quotas` | Окна квот провайдеров, cooldown и именованные бюджеты из `/stats` (помечает бюджеты на `warn_at` как `WARN`) |
| `librewrap savings` | Оценка экономии по токенам, обслуженным бесплатно |
| `librewrap drill [--tier cheap|local|all]` | Внутренняя loopback-проверка цепочки reserve→commit платного тира и локального тира без ключа; не трогает рабочие конфиг и ledger |
| `librewrap catalog enrich --from models.dev.json [--feed docs/providers.json] [--out path]` | Офлайн-обогащение фида провайдеров метаданными context/capabilities/pricing из локального снимка models.dev; без сети |
| `librewrap eval --file prompts.jsonl [--aliases a,b] [--base-url url] [--out report.json]` | Повтор фиксированных промптов по алиасам: токены, кэш, стоимость, TTFT p50/p95 и длительность по каждому алиасу (eval в духе milk) |
| `librewrap stop` / `restart` | Корректная остановка или перезапуск через PID-файл |

## Подключение OpenCode

Выполните `librewrap init --opencode`, чтобы влить `providers.librewrap` в
`~/.config/opencode/opencode.jsonc` (или путь из `--opencode-path`) с сохранением
комментариев и чужих ключей; команда заменяет дефолтную модель, идущую мимо
librewrap, на алиас librewrap (предпочитая `librewrap/auto`), создаёт бэкап с
меткой времени при изменении и поддерживает `--dry-run`. `librewrap opencode-config`
по-прежнему печатает блок провайдера для ручной настройки. `doctor` предупреждает,
если модель по умолчанию идёт мимо librewrap и Budget Guard. После изменения
конфигурации перезапустите OpenCode: работающие процессы держат старый список
провайдеров. Не используйте один и тот же статический `X-Session-ID` для всех
сессий: привязка берётся из `sticky.header`, полей запроса или отпечатка диалога.

## Локальный тир (опционально)

Loopback-рантайм с OpenAI-совместимым API — это zero-cost локальный тир.
Подключается явно как провайдер и direct-алиас (`librewrap/local`), затем
используется напрямую или как тир лестницы. Для loopback-провайдеров
(`127.0.0.1`, `::1`, `localhost`) `api_key` можно не задавать; `runtime`
принимает `ollama`, `lmstudio` или `llamacpp` и требует loopback `base_url`.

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

Для LM Studio: `base_url: "http://127.0.0.1:1234/v1"`, `runtime: "lmstudio"`.
`doctor` проверяет `/models` рантайма, `probe` — tools/SSE на локальной модели.
Tool calling и лимиты контекста зависят от скачанной модели. В бесплатный пул
локальный алиас автоматически не добавляется.

## Поведение

- **Только транспорт.** Переписываются `model` и `stream_options.include_usage`,
  плюс явный per-model `param_dialect` (`max_tokens` →
  `max_completion_tokens`) и `supports_stream_options: false`. Промпты не
  редактируются, не обрезаются и не кэшируются.
- **Именованные бюджеты.** `budget_guard.budgets.<name>` задаёт независимые
  `daily_limit`/`monthly_limit`, `hard_stop` и `day_boundary` (`local` или `utc`);
  алиас привязывается через `budget: <name>`. Платные вызовы с именованным
  бюджетом перед запросом к провайдеру надёжно резервируют оценку (fsync + rename);
  ошибка записи ledger запрещает вызов. Незавершённые резервы после краша
  реконсилируются при старте (`first_byte` коммитит оценку, иначе резерв
  освобождается), а периодический цикл пересобирает in-memory резервы из durable
  pending для обнаружения дрейфа. `/stats.named_budgets` показывает расход и резервы.
  `budget_guard.warn_at` (по умолчанию 0.8; 0 отключает) добавляет
  `X-Librewrap-Budget-Warning`, gauge в `/metrics`, предупреждения `doctor` и
  метку `WARN` в `quotas`, когда траты+резерв достигают порога; мягкое
  предупреждение запросы не блокирует. У именованных бюджетов есть `on_cap: block`
  (по умолчанию), `downgrade` с `downgrade_to: <alias>` (перевод на более дешёвый
  не-`explicit_only` алиас, заголовки `X-Librewrap-Downgraded-From/To`) или `warn`
  (запрос проходит с `X-Warning`). Ledger v3 хранит int64 в единицах 1/10000
  валюты и мигрирует v2-float ledger при загрузке. Необязательное поле модели
  `cost_per_1m_cached_input` учитывает скидку на кэшированные prompt-токены в
  локальном расчёте стоимости; резерв по-прежнему оценивается по полной цене входа.
- **Платные тиры только явно.** Бесплатные пулы не принимают платные модели,
  если алиас не привязан к именованному бюджету; платным direct-алиасам нужен
  `budget_guard_enforced` или именованный бюджет. `premium` помечен `explicit_only`
  и не входит ни в одну лестницу.
- **Эскалация лестницы.** `librewrap/auto` перебирает тиры до первого байта:
  исчерпанный пул, нехватка возможностей или контекста переводят на следующий
  тир без траты бесплатной квоты (причины ограничены `escalate_on`); клиентские
  4xx не эскалируют; отказ бюджета возвращает 402 `budget_exhausted` и
  останавливает запрос, если у бюджета не задано `on_cap: downgrade` или `warn`.
  Привязка сессии переходит на тир эскалации на время TTL при
  `restick_after_escalation: true`.
- **Выбор и квоты.** `balanced` внутри приоритета сортирует по доле остатка
  квоты, затем по числу попыток за UTC-сутки; `latency` — по наблюдаемому
  среднему TTFT провайдера; `cost` — по входной цене каталога (неизвестные цены
  в конце; бесплатные пулы сравниваются по остатку квоты/нагрузке); `p2c` тянет
  двух кандидатов и продвигает лучшего по success/TTFT; `headroom` — по доле
  остатка квоты × (1 − доля in-flight). Cooldown
  первого отказа по классам (429 15с, 5xx 60с, сеть/таймаут 90с) удваивается при
  повторах, ограничен `max_cooldown_sec` и получает нисходящий jitter
  (`pool_health.jitter`, по умолчанию 0.2). Проактивные лимиты RPM/RPD
  пропускают перегруженных кандидатов; `Retry-After`/reset-маркеры и cooldown
  провайдера при квоте или 401/403 видны в `/stats.provider_usage`.
- **Секреты и keyring.** API-ключи могут оставаться `${ENV}`-ссылками (fallback
  через `--env-file .env`) или использовать ссылки `keyring:service/account`
  из ОС-хранилища (Windows Credential Manager, macOS Keychain, Linux
  `secret-tool`); в конфиге хранятся только ссылки. `doctor` предупреждает,
  если keyring-бэкенд недоступен.
- **Оценка токенов и приватность.** Предварительная оценка входа использует
  формулу фрейминга сообщений LLM0 `sum(len(role) + len(content) + 4) / 4` с
  запасным вариантом по сырому телу. Схемы state, ledger и recent-запросов
  проверяются reflection-тестами на отсутствие полей, способных хранить тело:
  приватность подтверждается тестами схемы, а не обещанием.
- **Failover.** Quota-cooldown без подсказки о сбросе растёт экспоненциально от
  `max_cooldown_sec` до 7-дневного лимита (reset-canary half-open пробы).
  Только до первого значимого чанка SSE `data:` и до записи
  клиенту, в пределах `failover_deadline_sec` (45 с). Необязательный `max_ttft_sec`
  у алиаса или записи пула переопределяет ожидание первого токена и не зависит
  от failover deadline; reasoning-only SSE-дельты сбрасывают этот таймер, чтобы
  thinking-модель не обрывалась до первого content/tool токена. После первого
  байта ошибки передаются без изменений; per-model `stream_idle_timeout_sec`
  переопределяет значение по умолчанию (90 с).
- **Наблюдаемость.** Обрывы потока разделены по причинам (`client_cancel`,
  `upstream_eof`, `upstream_reset`, `idle_timeout`, `write_error`, `other`);
  `client_cancel_ratio`, `provider_top1_share`, счётчики кэшированных токенов,
  источники sticky и исходы reload доступны в `/stats` и `/metrics`.
  Необязательный `logging.events_file` дописывает те же события в JSONL.
- **Sticky, reload, state.** Ключ привязки: заголовок → `prompt_cache_key`/`user`
  → `metadata.session_id`/`conversation_id` → отпечаток диалога → хэш клиента.
  `sticky.mode: rendezvous` (опционально) строит stateless детерминированный
  hash-порядок по живым кандидатам, поэтому ключ сессии переживает рестарт без
  хранения пинов; режим по умолчанию `pin` держит in-memory TTL-пин и re-stick
  при эскалации. `watch_config`/`/admin/reload` атомарно меняют конфигурацию; необязательный
  `server.state_file` хранит cooldown кандидатов/провайдеров, сроки cooldown
  отдельных ключей, окна квот и счётчики нагрузки (без ключей, промптов и
  sticky-хэшей).

## HTTP API

| Путь | Поведение |
|---|---|
| `GET /healthz` | `{"status":"ok","service":"librewrap","version":"0.11.0",...}` |
| `GET /v1/models` | Алиасы с `context_length` и `max_output_tokens` |
| `POST /v1/chat/completions` | Прозрачная передача JSON; поддерживается SSE |
| `GET /stats` | Счётчики, cooldown, именованные бюджеты, лимиты и rate-hints провайдеров, суточное использование по ключам (`key_usage`), причины обрывов потока, кэшированные/свежие prompt-токены, политические отказы (`policy_blocked_total`), стоимость отменённых запросов (`cancelled_cost_total`), sticky-источники, статус reload, последние 50 запросов |
| `GET /metrics` | Метрики Prometheus: счётчики, cooldown, пулы ключей, бюджеты, квоты провайдеров, причины обрывов, client-cancel ratio и top-1 концентрация; доступ как у `/stats` (loopback или bearer) |
| `POST /admin/reload` / `POST /admin/shutdown` | Горячая перезагрузка или корректная остановка; loopback или bearer |

Не-ретраимые тела ошибок upstream очищаются от похожих на секреты значений
(`Authorization: Bearer ...`, `sk-...`, JSON-поля `api_key`/`secret` и текущий
ключ провайдера) перед передачей клиенту; успешные ответы не изменяются.

Ошибки возвращаются в формате ошибок OpenAI API
(`{"error": {"message": "...", "type": "...", "code": "..."}}`): 400
`invalid_json`/`invalid_body`/`context_length_exceeded`/`no_tools_capable_model`/
`provider_filtered_out`, 401 `invalid_api_key`, 402
`budget_exhausted`/`payment_required`, 403 `forbidden`, 404 `model_not_found`,
429 `free_pool_exhausted`, 502 `upstream_unavailable`. Ответы 402 по именованному
бюджету содержат `Retry-After` до границы дня/месяца, `X-Librewrap-Next-Reset`
и потраченный лимит/кап в тексте ошибки.

Per-request заголовки маршрутизации не сохраняются: `X-Librewrap-Only-Providers` и
`X-Librewrap-Exclude-Providers` принимают имена провайдеров через запятую, а
`X-Librewrap-Fallback: none` отключает failover пула и эскалацию лестницы на один
запрос (ровно один кандидат/тир, честный отказ). Исключение запиненного
провайдера перепинывает сессию при следующем успехе. Заголовки ответа: `X-Request-ID`,
`X-Librewrap-Provider`, `X-Librewrap-Model`, `X-Librewrap-Attempts`,
`X-Librewrap-Cost`, `X-Librewrap-TTFT-Ms`, `X-Librewrap-Tier`,
`X-Librewrap-Escalated`/`X-Librewrap-Escalation-Reason`,
`X-Librewrap-Next-Reset`, `X-Librewrap-Downgraded-From`/`X-Librewrap-Downgraded-To`,
`X-Librewrap-Budget-Remaining` (платные тиры), `X-Warning` (on_cap warn) и
`X-Librewrap-Budget-Warning` (на/выше `warn_at`).

## Честные ограничения

- Бесплатные тарифы малы и меняются каждую неделю; `docs/FREE_MODELS.md` —
  ручной снимок с проверкой через `probe`, а не живое автообнаружение.
- После первого байта ошибки потока провайдера доходят до клиента (~1% обрывов
  не по вине клиента в наблюдаемых логах; большая часть записей — отмена клиентом).
- Sticky-пины живут в памяти и сбрасываются при рестарте; cooldown отдельных
  ключей сохраняется только при заданном `server.state_file`.
- Старые алиасы с `budget_guard_enforced: true` без именованного бюджета держат
  резерв в памяти (не переживает краш); `doctor` предупреждает о них, а
  `librewrap migrate-budgets` переводит их на named budgets с бэкапом конфига.
- Upstream-ошибка 402 по биллингу (`insufficient_credits`/`insufficient balance`)
  открывает provider-wide cooldown `billing_blocked` (виден в `/stats`, `/metrics`
  и `doctor`); пополните баланс и дождитесь окончания cooldown.
- Одна валюта на ledger: валюта провайдеров должна совпадать с
  `budget_guard.currency` (конвертации FX пока нет).
- Только диалект OpenAI; без кэша ответов, семантического кэша и декомпозиции.
- Windows: `-race` запускается в WSL/CI; сервис стартует вручную или через Task
  Scheduler.

## Документация

- [`docs/ARCH.md`](docs/ARCH.md) — границы ответственности, поток запроса, инварианты, таблица отказов
- [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) — структура проекта, тесты, проверки перед релизом, расширение
- [`docs/FREE_MODELS.md`](docs/FREE_MODELS.md) — проверенные провайдеры, лимиты, цены
- [`docs/providers.json`](docs/providers.json) — машиночитаемый фид провайдеров с датами и источниками
- [`docs/TASKS.yaml`](docs/TASKS.yaml) — план работ с машинно-проверяемыми командами
- [`docs/LAUNCH.md`](docs/LAUNCH.md) — чек-лист запуска, заявка в awesome-go и ответы ревьюерам
- [`examples/`](examples/README.md) — рецепты подключения OpenCode, Aider, Continue/Cursor, milk и локального Ollama
- [`docs/FIELD_REPORT_2026-12.md`](docs/FIELD_REPORT_2026-12.md) — первые 3 дня: реальный трафик, стоимость и задержки
- [`docs/FIELD_REPORT_2027-01.md`](docs/FIELD_REPORT_2027-01.md) — накопительный отчёт за 6 дней и анализ процесса v0.9.3
- [`CHANGELOG.md`](CHANGELOG.md) — история версий
- [`config.example.yaml`](config.example.yaml) — полная схема конфигурации
- [`CONTRIBUTING.md`](CONTRIBUTING.md) — проверки перед PR, инварианты, отчёты о провайдерах
- [`SECURITY.md`](SECURITY.md) — приватный репорт, модель угроз, инварианты

```powershell
gofumpt -l .        # вывод команды должен быть пустым
go build ./... && go vet ./... && go test ./... -count=1
golangci-lint run ./... && gosec ./... && govulncheck ./...
```
