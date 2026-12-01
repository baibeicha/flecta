# flecta

**flecta** — модульный фреймворк для веб-приложений и микросервисов на Go 1.27:
DI-контейнер на `reflect`, децентрализованный конфиг под неймспейсом `flecta.*`,
типизированная внутрипроцессная шина событий, HTTP-слой с собственным trie-роутером
и набор модулей-драйверов под каждую внешнюю интеграцию (auth, SQL/NoSQL, кэш,
брокеры сообщений, gRPC, OpenTelemetry, outbox).

`main` описывает приложение как набор компонентов; flecta собирает граф, читает
конфиг, поднимает серверы и вызывает `Init`/`Shutdown` в топологическом порядке.
Дизайн ядра зафиксирован в [DESIGN.md](DESIGN.md) (§1–§26).

> **Статус: pre-1.0.** Релиза нет: версии модулей и API могут меняться без обратной
> совместимости, подмодули подключаются через `replace`. Подробности —
> в разделе [«Статус и совместимость»](#статус-и-совместимость).

## Содержание

- [Что такое flecta](#что-такое-flecta)
- [Принципы](#принципы)
- [Модули](#модули)
  - [Ядро и web](#ядро-и-web)
  - [Данные, интеграции, транспорт](#данные-интеграции-транспорт)
  - [Драйверы: отдельные Go-модули](#драйверы-отдельные-go-модули)
- [Быстрый старт](#быстрый-старт)
  - [1. Сгенерировать проект](#1-сгенерировать-проект)
  - [2. Запустить](#2-запустить)
  - [3. Тот же main вручную](#3-тот-же-main-вручную)
- [Возможности](#возможности)
- [Документация](#документация)
- [Статус и совместимость](#статус-и-совместимость)

## Что такое flecta

Приложение — это граф компонентов и их жизненный цикл:

```go
type App struct{} // компонент

func NewApp() *App { return &App{} }

// Routes реализует web.Routable — сервер вызовет его при старте.
func (App) Routes(r *web.Router) {
	r.GET("/hello", func(context.Context) (map[string]string, error) {
		return map[string]string{"message": "hello"}, nil
	})
}

func main() {
	web.Enable()                          // секция flecta.http + сервер
	app := flecta.New(flecta.Of(NewApp))  // определения; инстансы появятся в Build
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

Хендлер — обычная функция; flecta сама разбирает сигнатуру, биндит path/query/body
в структуру-аргумент, сериализует результат в JSON и прогоняет запрос через цепочку
middleware (`recover`, `request-id`, `access-log`, `scope`, `body-limit`, `auth`,
CORS, rate limit, метрики, трейсинг — по подключённым модулям).

Всё, что нужно приложению, приходит из DI: конструктор объявляет зависимости
параметрами, `Auto`-компонент — тегами полей, секции конфига — типами:

```go
type Server struct {
	HTTP    *HTTPSection `inject:""`
	Repo    Repo         `inject:"primary"`
	Handler Handler      `inject:"optional"`
	All     []Handler    `inject:""`
	Addr    string       `value:"${flecta.http.addr:localhost:8080}"`
	Debug   bool         `value:"${DEBUG:false}"`
}
```

Фазы сборки (DESIGN §7): `Collect` → `Validate` → `Config` → `Construct` → `Attach` →
`Init` → `Run` → `Close`. Ошибка любой фазы до `Init` отменяет сборку, а `Close`
вызывается для уже поднятых компонентов.

## Принципы

1. **Zero-dep core.** Корневой `go.mod` не содержит ни одного `require` — только
   `module` и `go 1.27`. Пакеты ядра (`flecta`, `flecta/di`, `flecta/events`,
   `flecta/config`, `flecta/log`, `flecta/web`, `flecta/db`, `flecta/cache`,
   `flecta/broker`, `flecta/httpc`, `flecta/stream`, `flecta/resilience`,
   `flecta/outbox`, `flecta/inbox`, `flecta/discovery`, `flecta/lifecycle`)
   собираются на стандартной библиотеке и `encoding/json/v2`. Всё внешнее — в
   подмодулях.
2. **Модули-драйверы.** Каждая интеграция с внешним миром — отдельный Go-модуль со
   своим `go.mod` (`config/yaml`, `db/sqlite`, `cache/redis`, `broker/kafka`…).
   Подключение — импорт пакета и идемпотентный `Enable()`, который регистрирует
   секцию конфига и компоненты через `flecta.Use`.
3. **DI-first.** Компонент объявляется конструктором (`flecta.Of`) или типом
   (`flecta.Auto[T]`), зависимости резолвятся по типу с авто-биндингом интерфейсов
   по единственному реализатору. Есть `Scoped()` (per-request/tenant), `Decorate`,
   `Mock`, именованные и групповые зависимости, `Init(ctx)`/`Shutdown(ctx)`.
4. **Go 1.27.** Используются дженерики и generic-методы (`flecta.Of`, `db.Query[T]`,
   `stream.Stream[T].Filter`), итераторы `iter.Seq`, `encoding/json/v2`
   (`RejectUnknownMembers`, `Deterministic`) и `testing/synctest` в тестах. Требование
   зафиксировано и в `go.mod`, и в CLI (`flecta doctor` проверяет версию).

## Модули

Путь импорта — `github.com/baibeicha/flecta/...`. Полная таблица с зависимостями и
статусами — в [docs/modules.md](docs/modules.md).

### Ядро и web

| пакет (путь импорта) | что даёт |
| --- | --- |
| `flecta` | фасад: `Run`/`Use`/`New`/`Of`/`Auto`/`Value`/`Config`/`Mock`/`Decorate`, регистрация секций, `WriteExample`/`DumpConfig` |
| `flecta/di` | движок графа: `Key`, `Container`, `Resolve[T]`, `Validate`, `Graph`, scopes, декораторы, диагностика `file:line` |
| `flecta/config` | секции и теги `default`/`validate`, плейсхолдеры `${path:default}`, `Secret`, `Props`, кодеки, `encoding/json/v2` |
| `flecta/events` | шина событий: sync/async, приоритеты, middleware, `Emitter`, `Publisher[E]` |
| `flecta/log` | обёртка над `slog`: шаблон вывода, цвета, уровни по модулям, `request_id`, ротация файлов |
| `flecta/lifecycle` | раннер: `Run`, `Start`/`Wait`/`Stop`, `Ready`, `Health`, таймауты сборки и остановки |
| `flecta/web` | HTTP-слой: trie-роутер, 4 формы хендлера, биндинг, middleware, гейты, upload, `Raw`, сервер `flecta.http` |
| `flecta/web/health` | `/healthz` и `/readyz`, `Registry` проверок |
| `flecta/web/cors` | CORS: preflight, wildcard-домены, `Vary: Origin`, credentials |
| `flecta/web/ratelimit` | token bucket по IP или subject, `Retry-After`, JSON 429 |
| `flecta/web/ratelimit/redis` | распределённый rate limit на Redis (отдельный Go-модуль) |
| `flecta/web/metrics` | реестр counter/gauge/histogram, Prometheus text 0.0.4, `/metrics`, наблюдатели db/cache/httpc/broker |
| `flecta/web/openapi` | OpenAPI 3.1 из таблицы маршрутов, `security`-схемы, YAML без зависимостей |
| `flecta/web/openapi/clientgen` | генерация типизированного клиента поверх `httpc` |
| `flecta/web/sse` | Server-Sent Events: `Stream`, `Send`/`SendJSON`/`Comment`, heartbeat |
| `flecta/web/websocket` | WebSocket-хендлеры и `Conn` (обёртка `coder/websocket`, отдельный модуль) |

### Данные, интеграции, транспорт

| пакет (путь импорта) | что даёт |
| --- | --- |
| `flecta/db` | пул `database/sql`, `Query[T]`/`QueryOne[T]`/`QueryUsing[T]`/`QueryIter[T]`, авто-маппинг по тегам `db:"col"`, `Named`, `Tx` + savepoints, `Manager` для нескольких БД, `Observer` |
| `flecta/db/migrate` | SQL-миграции из `embed.FS`: checksums, `flecta_schema_migrations`, advisory lock / `BEGIN IMMEDIATE` |
| `flecta/db/drivertest` | контрактные проверки SQL-драйвера |
| `flecta/db/qb` | fluent SQL-билдер (`Select`/`Insert`/`Update`/`Delete`) с диалектными плейсхолдерами |
| `flecta/db/qb/repo` | типизированный репозиторий `ByID`/`All`/`Insert`/`Update`/`Delete` и пагинация keyset/offset |
| `flecta/cache` | `Cache` с версиями, `Key`/`HashKey`/`VersionedKey`, `GetOrLoad` со singleflight, `Observer` |
| `flecta/cache/cached` | кэширующий декоратор репозитория и `cached.Query[T]` для произвольного SELECT |
| `flecta/broker` | `Broker`/`Message`/`SubOptions`, retry и DLQ, in-memory драйвер `broker.NewMemory()`, `PublishJSON`/`SubscribeJSON` |
| `flecta/broker/events` | мост между шиной `flecta/events` и брокером (`ToBroker`/`FromBroker`) |
| `flecta/outbox` | transactional outbox поверх `db` и `broker.Publisher`: `Add(ctx, tx, ...)`, `Migrate`, `RunOnce`/`Start`/`Stop` |
| `flecta/inbox` | идемпотентная обработка входящих сообщений по ключу в БД |
| `flecta/httpc` | типизированный HTTP-клиент: именованные клиенты, `Get`/`Post`/`Do`, ретраи, `X-Request-ID`, `Observer` |
| `flecta/resilience` | `Policy`: retry/backoff, timeout, circuit breaker, bulkhead, `Permanent(err)` |
| `flecta/stream` | ленивые fluent-цепочки на `iter.Seq`: `Filter`/`Map`/`Distinct`/`Collect`/коллекторы |
| `flecta/discovery` | резолверы адресов (DNS SRV, static), round-robin/weighted picker, кэширующий `Manager` |
| `flecta/auth` | JWT (8 алгоритмов) и stateful-сессии, scoped `Authorization`, гейты, `/auth/*`, энкодеры паролей |
| `flecta/auth/jwt` | минимальный JWT HS/RS/ES |
| `flecta/auth/password` | PBKDF2-SHA256, bcrypt, argon2id |
| `flecta/auth/storeredis` | Redis-хранилище сессий и replay-кэш DPoP |
| `flecta/auth/oidc` | OAuth2/OIDC: resource server, code flow + PKCE, back/front-channel logout, DPoP |
| `flecta/auth/oidc/client` | client credentials, device grant, token exchange |
| `flecta/auth/oidc/dpop` | DPoP proof/verify (RFC 9449) |
| `flecta/auth/oidc/github` | вход через GitHub OAuth2 |
| `flecta/grpc` | gRPC-сервер с авто-регистрацией `Routable`, TLS/mTLS, интерсепторы, клиентский `Manager` |
| `flecta/otel` | OpenTelemetry: OTLP/HTTP-экспортёр, no-op без endpoint, auto-instrument DB/кэша/HTTP-клиента |
| `flecta/goatui` | TUI на [GoatUI](https://github.com/baibeicha/goatui): режимы `App`/`WindowManager`, `Bridge`, opt-in инспектор (`InspectorModule`) |

### Драйверы: отдельные Go-модули

| пакет (путь импорта) | что даёт |
| --- | --- |
| `flecta/config/yaml` | YAML-декодер (`gopkg.in/yaml.v3`), расширения `.yaml`/`.yml` |
| `flecta/config/toml` | TOML-декодер (`pelletier/go-toml/v2`) |
| `flecta/config/vault` | секреты HashiCorp Vault KV v1/v2, только stdlib |
| `flecta/db/sqlite` | SQLite (`modernc.org/sqlite`, без cgo) |
| `flecta/db/postgres` | PostgreSQL (`jackc/pgx/v5/stdlib`) |
| `flecta/db/mysql` | MySQL (`go-sql-driver/mysql`) |
| `flecta/db/mongo` | MongoDB (`mongo-driver/v2`), typed `Collection[T]` |
| `flecta/cache/memory` | in-memory LRU + TTL, версии в процессе |
| `flecta/cache/redis` | Redis-кэш, версии через `INCR` (общее пространство между инстансами) |
| `flecta/broker/kafka` | Apache Kafka (`franz-go`): группы, `<topic>.retry`, `<topic>.dlq` |
| `flecta/broker/nats` | NATS JetStream: durable на группу, `NakWithDelay`, дедуп |
| `flecta/broker/rabbitmq` | RabbitMQ (`amqp091`): topic-exchange, DLX, отложенный retry |

CLI и примеры: `cmd/flecta` (команды `new`, `doctor`, `version`), `auth/examples/webapp`,
`db/sqlite/examples/todo`, `examples/scopes`.

## Быстрый старт

Нужен Go 1.27+ (`go version`). Дальше — из корня этого репозитория.

### 1. Сгенерировать проект

```sh
go run ./cmd/flecta new demo --local .
```

`--local .` добавляет в `go.mod` нового проекта `replace` на локальный checkout
flecta. Без `--local` в `go.mod` попадёт `require github.com/baibeicha/flecta v0.1.0`
(константа `DefaultFlectaVersion` в [internal/cli/new.go](internal/cli/new.go)).

CLI создаёт `go.mod`, `main.go`, `config.yaml`, `Dockerfile`, `Makefile`, `README.md`,
`.gitignore` и печатает:

```text
created project in demo

  go.mod
  main.go
  config.yaml
  Dockerfile
  README.md
  .gitignore
  Makefile

next:
  cd demo
  go run .
```

Сгенерированный `main.go` — это минимальное рабочее приложение: web + health +
lifecycle.

### 2. Запустить

```sh
cd demo
go run .
```

```sh
curl http://localhost:8080/hello    # {"message":"hello from demo"}
curl http://localhost:8080/healthz  # {"status":"ok"}
curl http://localhost:8080/readyz   # {"status":"ok"}
```

Остановка — `Ctrl+C`: `lifecycle` ловит `SIGINT`/`SIGTERM`, гасит сервер с таймаутом.

### 3. Тот же main вручную

Ровно этот файл генерирует `flecta new` (шаблон:
[internal/cli/templates.go](internal/cli/templates.go)); его можно написать руками —
он компилируется как есть:

```go
// Command demo — сервис на flecta.
package main

import (
	"context"
	"log/slog"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
)

// App — корень приложения: маршруты описаны в Routes.
type App struct{}

// NewApp создаёт приложение.
func NewApp() *App { return &App{} }

// Routes реализует web.Routable: сервер вызывает его при старте.
func (App) Routes(r *web.Router) {
	r.GET("/hello", func(context.Context) (map[string]string, error) {
		return map[string]string{"message": "hello from demo"}, nil
	})
}

func main() {
	web.Enable()
	health.Enable()

	app := flecta.New(flecta.Of(NewApp))
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

Таймауты сборки и остановки задаются опциями раннера — так это сделано в полном
примере [auth/examples/webapp/main.go](auth/examples/webapp/main.go):

```go
if err := lifecycle.Run(app,
	lifecycle.WithBuildTimeout(20*time.Second),
	lifecycle.WithStopTimeout(10*time.Second),
); err != nil {
	slog.Error("application stopped with error", "err", err)
}
```

Полные примеры:

- [auth/examples/webapp/main.go](auth/examples/webapp/main.go) — web + auth + health +
  CORS + rate limit + SSE + upload + OpenAPI + metrics;
- [db/sqlite/examples/todo/main.go](db/sqlite/examples/todo/main.go) — SQLite,
  миграции, generics-запросы и зарегистрированный `RowMapper` (без DI).

Пошаговый разбор — [docs/quickstart.md](docs/quickstart.md).

## Возможности

| возможность | что даёт | включение |
| --- | --- | --- |
| **web** | свой trie-роутер (`{id}`, `{path...}`, 405 с `Allow`, HEAD→GET), 4 формы хендлера, биндинг `path`/`query`/`header`/`cookie`/`body`/`file`, `web.Error` + маппер, гейты `HasRole`/`HasScope`, graceful shutdown, pprof | `web.Enable()` |
| **auth** | JWT HS/RS/ES и stateful-сессии, `/auth/login`, `/auth/logout`, `/auth/refresh`, `/auth/me`, scoped `auth.From(ctx)`, правила `Match("/admin/**").HasRole("admin")`, bcrypt/argon2id/pbkdf2 | `auth.Enable(auth.WithAuthenticator(fn), auth.WithRules(...))` |
| **db** | generics-запросы, авто-маппинг по тегам `db:"col"`, `Named`, `Tx`/savepoints, несколько соединений, `Observer`, embed-миграции с checksums | `db.Enable()` + `sqlite.Enable()` / `postgres.Enable()` / `mysql.Enable()`; `migrate.Enable(fs, "migrations")` |
| **cache** | TTL, `GetOrLoad` со singleflight, инвалидация через версии тегов (`Bump`) без перебора ключей, метрики | `memory.Enable()` или `redis.Enable()` (пакеты `cache/memory`, `cache/redis`) |
| **broker** | единый `Broker` + retry/DLQ, in-memory для тестов и монолитов, Kafka/NATS/RabbitMQ драйверы | `flecta.Of(broker.NewMemory)` или `kafka.Enable()` / `nats.Enable()` / `rabbitmq.Enable()` |
| **grpc** | сервер с `Routable`, health/reflection, интерсепторы `recover → request-id → access-log → metrics → auth`, TLS/mTLS, клиентский пул с retry | `grpc.Enable()` (опционально `grpc.WithVerifier(auth.Verify)`) |
| **otel** | OTLP/HTTP-трейсинг, `ParentBased` sampler, spans `db.query`/`cache.<op>`/`http.client`, no-op при пустом endpoint | `otel.Enable()` |
| **stream** | ленивые цепочки на `iter.Seq`: `Filter`/`Map`/`MapErr`/`Distinct`/`Sorted`/`Limit`, коллекторы `GroupingByWith`, `Summing`, параллельный режим | импорт `github.com/baibeicha/flecta/stream` |

## Документация

- [docs/quickstart.md](docs/quickstart.md) — установка, scaffold, конфиг, DI, роуты,
  БД и миграции, кэш, outbox, gRPC, наблюдаемость, Docker.
- [docs/modules.md](docs/modules.md) — таблица всех модулей, правила добавления
  драйвера (`Register`/dialect/`Section`/`Enable`), версионирование модулей.
- [docs/observability.md](docs/observability.md) — метрики `flecta_*`, request-id,
  OTel, health/ready, pprof, логи.
- [DESIGN.md](DESIGN.md) — дизайн ядра и история версий §1–§26 (источник правды).

## Статус и совместимость

- **Pre-1.0.** Публичного релиза нет; API может меняться без обратной
  совместимости. DESIGN фиксирует принятые решения, но не гарантирует semver до 1.0.
- **Подмодули подключаются через `replace`.** Модули `auth`, `auth/oidc`,
  `auth/storeredis`, `cache/{cached,memory,redis}`, `config/{yaml,toml,vault}`,
  `db/{sqlite,postgres,mysql,mongo,qb}`, `broker/{kafka,nats,rabbitmq}`, `grpc`,
  `otel`, `web/websocket`, `web/ratelimit/redis` — отдельные Go-модули со своими
  `go.mod`. Внутри репозитория они связаны `go.work` и `replace` на `..`/`../..`, но
  `replace` из зависимости игнорируется: в своём проекте для каждого подмодуля нужно
  добавить `replace` на локальный путь (пример — в
  [docs/quickstart.md](docs/quickstart.md#3-конфигурация-yaml)).
- **`go.work` — только для разработки этого репозитория**; приложению он не нужен.
- **Совместимость по Go.** Все модули требуют `go 1.27`. Использование дженериков,
  generic-методов и `encoding/json/v2` означает, что на более старых тулчейнах код
  не соберётся.
- **Проверки.** `go vet` + `go test -race` по каждому модулю гоняет
  [scripts/test.ps1](scripts/test.ps1): он берёт список модулей из `go work edit -json`.

## Безопасность по умолчанию

- Cookie-аутентификация требует включённого CSRF и проверки `Origin`/`Referer`;
  в HA-конфигурации поддерживается отзыв токенов через Redis `Revoker`.
- `kafka`, `grpc`, `redis` и `httpc` работают в режиме fail-closed: plaintext-транспорт
  и абсолютные URL требуют явного включения в конфигурации.
- `/metrics` защищается по CIDR или bearer-токену; CSP настраивается через `http.csp`.