# Модули flecta

Карта пакетов, их зависимостей и точек расширения. Источник правды — [DESIGN.md](../DESIGN.md)
(§1–§29) и исходники; часть модулей появилась после §26 и описана здесь по коду.

Оглавление:

- [Обозначения](#обозначения)
- [Ядро](#ядро)
- [web](#web)
- [auth](#auth)
- [db](#db)
- [cache](#cache)
- [broker, outbox, inbox](#broker-outbox-inbox)
- [Транспорт и наблюдаемость](#транспорт-и-наблюдаемость)
- [Общие утилиты](#общие-утилиты)
- [Драйверы конфига](#драйверы-конфига)
- [Инструменты и примеры](#инструменты-и-примеры)
- [Правила добавления драйвера](#правила-добавления-драйвера)
  - [Register: точка регистрации](#register-точка-регистрации)
  - [dialect: различия SQL](#dialect-различия-sql)
  - [Section: секция конфига](#section-секция-конфига)
  - [Enable: регистрация в DI](#enable-регистрация-в-di)
- [Версионирование модулей](#версионирование-модулей)

## Обозначения

| статус | смысл |
| --- | --- |
| **ядро** | пакет корневого модуля `github.com/baibeicha/flecta`: внешних зависимостей нет, только stdlib и пакеты того же модуля |
| **модуль** | отдельный Go-модуль со своими зависимостями; подключается импортом и обычно `Enable()` |
| **драйвер** | отдельный Go-модуль, который регистрирует реализацию в ядре (`db.Register`, `RegisterDecoder`, `RegisterStore`…) |
| **инструмент** | CLI, контрактные тесты; в приложение не линкуется |
| **пример** | только демонстрация, не библиотека |

В статусе после `·` указан параграф DESIGN, где модуль описан; «вне §26» —
реализовано после фиксации дизайна.

## Ядро

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta` | фасад: `Run`/`Use`/`New`/`Of`/`Auto`/`Value`/`Config`/`Mock`/`Decorate`, фазы сборки, `WriteExample`, `DumpConfig` | stdlib + `di`, `config`, `events`, `log` | ядро · §4, §7 |
| `flecta/di` | граф компонентов: `Key`, топосорт, авто-As, `Primary`, группы, приватность, `In`/`Out`, scopes, декораторы, `Validate`, `Graph` | stdlib | ядро · §4 |
| `flecta/config` | секции, слои, профили, strict, плейсхолдеры, `Secret`, `Props`, кодеки, валидация | stdlib + `encoding/json/v2` | ядро · §5 |
| `flecta/events` | шина: sync/async, приоритеты, backpressure, middleware, `Emitter`, `Publisher[E]` | stdlib | ядро · §6 |
| `flecta/log` | `slog`-обёртка: шаблон, цвета, уровни по модулям, `request_id`, ротация файлов | stdlib | ядро · §8 |
| `flecta/lifecycle` | раннер: `Run`, `Start`/`Wait`/`Stop`, `Ready`, `Health`, таймауты, сигналы | stdlib + `flecta` | ядро · §10 |
| `flecta/audit` | аудит-лог: `Event`/`Sink`, slog и broker sinks, `Logger.Middleware` (method/path/status, без тел) | stdlib + `web`, `broker` | ядро · §29 |
| `flecta/flags` | feature flags: `Provider` (config/env), приоритет провайдеров, `Set`/`Subscribe` | stdlib + `config` | ядро · §29 |
| `flecta/discovery` | service discovery: static/DNS SRV, round-robin/weighted, кеш и refresh | stdlib | ядро · §27 |

## web

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/web` | trie-роутер, 4 формы хендлера, биндинг path/query/header/cookie/body/file, `web.Error` + `ErrorMapper`, гейты, upload, `Raw`, `ResponseBody`/`Result`, сервер `flecta.http` | stdlib + `di`, `config` | ядро · §12, §16 |
| `flecta/web/health` | `/healthz` (всегда 200) и `/readyz` (503 + детали), `Registry.Add` | stdlib | ядро · §15 |
| `flecta/web/cors` | CORS: preflight, `*` и `https://*.example.com`, `Vary: Origin`, credentials, `Expose-Headers` | stdlib | ядро · §15 |
| `flecta/web/ratelimit` | token bucket по IP или subject, `Retry-After`, JSON 429, `SkipPaths` | stdlib | ядро · §15 |
| `flecta/web/metrics` | реестр counter/gauge/histogram, Prometheus text 0.0.4, `/metrics`, наблюдатели db/cache/httpc/broker | stdlib | ядро · §16, §22, §23 |
| `flecta/web/openapi` | OpenAPI 3.1 из `Route.InType`/`OutType`, `components/schemas`, `security`, YAML | stdlib | ядро · §15, §17 |
| `flecta/web/openapi/clientgen` | генерация типизированного клиента поверх `httpc` из OpenAPI-документа | stdlib | ядро · вне §26 |
| `flecta/web/sse` | SSE: `Stream`, `Send`/`SendJSON`/`Comment`, heartbeat, `Broker` с ring buffer и resume по `Last-Event-ID` | stdlib | ядро · §16, §29 |
| `flecta/web/websocket` | WebSocket: `Handle`/`Conn`, `Hub` (комнаты, broadcast, presence, drop медленных) | `github.com/coder/websocket` | модуль · §29 |
| `flecta/web/ratelimit/redis` | распределённый rate limit на Redis, `flecta.ratelimit.redis` | `redis/go-redis/v9` | модуль · вне §26 |

## auth

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/auth` | JWT (HS/RS/ES) и stateful-сессии, scoped `Authorization`, `auth.From`/`auth.Set`, правила `Match(...).HasRole(...)`, `/auth/*`, `auth.Verify` | `golang.org/x/crypto` | модуль · §13, §18 |
| `flecta/auth/jwt` | минимальный JWT: sign/verify, claims, `jti` | stdlib | модуль · §13 |
| `flecta/auth/password` | PBKDF2-SHA256, bcrypt, argon2id; параметры в хэше | `golang.org/x/crypto` | модуль · §13 |
| `flecta/auth/storeredis` | `Store` сессий в Redis, индекс по subject, `NewReplayCache` для DPoP | `redis/go-redis/v9` | драйвер · §17, §20 |
| `flecta/auth/oidc` | OAuth2/OIDC: resource server, code flow + PKCE, introspection, DPoP, back/front-channel logout | `coreos/go-oidc/v3`, `golang.org/x/oauth2` | модуль · §18–§20 |
| `flecta/auth/oidc/client` | client credentials, device authorization grant, token exchange, `Transport`/`HTTPClient` | `golang.org/x/oauth2` | модуль · §19 |
| `flecta/auth/oidc/dpop` | DPoP (RFC 9449): proof, verify, `ReplayStore`, thumbprint | stdlib | модуль · §19, §20 |
| `flecta/auth/oidc/github` | вход через GitHub OAuth2, `/auth/github/*`, сессия в `auth.Store` | stdlib | модуль · §19 |
| `flecta/auth/apikey` | API-ключи `flk_<id>_<secret>`: hash-only, constant-time, TTL/revoke, middleware `X-API-Key` | `flecta/auth`, `web` | модуль · §29 |

## db

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/db` | пул, `Query[T]`/`QueryOne[T]`/`QueryUsing[T]`/`QueryIter[T]`, маппинг по `db:"col"`, `Named`, `Tx` + savepoints, `InsertBatch`, `Manager`, `Observer`, `Health` | stdlib | ядро · §21, §22 |
| `flecta/db/migrate` | миграции из `embed.FS`: версии, sha256-checksums, `flecta_schema_migrations`, advisory lock (Postgres) / `BEGIN IMMEDIATE` (SQLite) | stdlib | ядро · §21 |
| `flecta/db/drivertest` | `drivertest.Run(t, d)` — контрактные проверки драйвера (Named CRUD, Tx, savepoints, NULL, time) | stdlib | инструмент · вне §26 |
| `flecta/db/sqlite` | драйвер `sqlite`: `?`, RETURNING, LastInsertId, без cgo | `modernc.org/sqlite` | драйвер · §21 |
| `flecta/db/postgres` | драйвер `postgres`: `$n`, RETURNING, advisory lock в миграциях | `jackc/pgx/v5/stdlib` | драйвер · §21 |
| `flecta/db/mysql` | драйвер `mysql`: `?`, savepoints, LastInsertId, без RETURNING | `go-sql-driver/mysql` | драйвер · §22 |
| `flecta/db/mongo` | MongoDB: `Section{uri, database, timeout, max_time}`, typed `Collection[T]`, `ErrNotFound`, sanitize фильтров, TLS-политика URI | `mongo-driver/v2` | драйвер · §22 |
| `flecta/db/qb` | fluent SQL-билдер: `Select`/`Insert`/`Update`/`Delete`, условия, `Build(dialect)` | `Masterminds/squirrel` | модуль · §22 |
| `flecta/db/qb/repo` | типизированный репозиторий `New[T]`, `ByID`/`All`/`Insert`/`Update`/`Delete`, пагинация keyset/offset | `flecta/db`, `flecta/db/qb` | модуль · §22 |

## cache

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/cache` | `Cache`, `Key`/`HashKey`/`VersionedKey`, `GetJSON`/`SetJSON`, `GetOrLoad` (singleflight), `Observer` | stdlib | ядро · §23 |
| `flecta/cache/memory` | in-memory LRU + TTL, версии в процессе | stdlib | драйвер · §23 |
| `flecta/cache/redis` | Redis-кэш, общие версии через `INCR` | `redis/go-redis/v9` | драйвер · §23 |
| `flecta/cache/cached` | кэширующий декоратор репозитория и `cached.Query[T]` | `flecta/db/qb` | модуль · §23 |

## broker, outbox, inbox

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/broker` | `Broker`/`Message`/`SubOptions`, retry и DLQ-хелперы, `PublishJSON`/`SubscribeJSON`, in-memory драйвер | stdlib | ядро · §25 |
| `flecta/broker/kafka` | Kafka на franz-go: consumer groups, `<topic>.retry`, `<topic>.dlq`, kfake в тестах | `franz-go`, `kfake` | драйвер · §26 |
| `flecta/broker/nats` | NATS JetStream: durable на группу, `NakWithDelay`, дедуп по `Nats-Msg-Id` | `nats.go` | драйвер · §26 |
| `flecta/broker/rabbitmq` | RabbitMQ: topic-exchange, DLX + alternate-exchange, отложенный retry | `amqp091-go` | драйвер · §26 |
| `flecta/broker/events` | мост шины и брокера: `ToBroker[E]`, `FromBroker[E]` | `flecta/broker`, `flecta/events` | ядро · вне §26 |
| `flecta/outbox` | transactional outbox: `Migrate`, `Add`, `RunOnce`/`Start`/`Stop`, at-least-once, `FOR UPDATE SKIP LOCKED`, `Stats`/`ListDead`/`ReplayDead`/`PurgeDead`, шардирование `WithShard` | `flecta/db` | ядро · §25, §29 |
| `flecta/inbox` | идемпотентная обработка: `Handle(ctx, key, fn)` в одной транзакции с бизнес-эффектом | `flecta/db` | ядро · вне §26 |

## Транспорт и наблюдаемость

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/httpc` | типизированный HTTP-клиент: именованные клиенты, `Get`/`Post`/`Put`/`Patch`/`Delete[T]`, `Do`, ретраи, `X-Request-ID`, Bearer, `Observer` | stdlib | ядро · §26 |
| `flecta/grpc` | сервер с `Routable`, health/reflection, интерсепторы, TLS/mTLS, клиентский `Manager` | `google.golang.org/grpc` | модуль · §26 |
| `flecta/otel` | OTLP/HTTP-трейсинг, `ParentBased` sampler, middleware, `DBObserver`, `CacheObserver`, `WrapRoundTripper` | OTel SDK | модуль · §26 |
| `flecta/goatui` | TUI-интеграция с GoatUI (`TabProvider`, `Routable`, `Sender`/`Bridge`, темы, opt-in инспектор `InspectorModule`) | `baibeicha/goatui` | модуль · вне §26 |

## Общие утилиты

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/resilience` | `Policy`: retry/backoff, timeout, circuit breaker, bulkhead, `Permanent(err)` | stdlib | ядро · §25 |
| `flecta/stream` | ленивые цепочки на `iter.Seq`, коллекторы, `Parallel(n)` | stdlib | ядро · §24 |
| `flecta/discovery` | `Resolver` (DNS SRV, static), `Picker` (round-robin, weighted), кэширующий `Manager` | stdlib | ядро · вне §26 |

## Драйверы конфига

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `flecta/config/yaml` | декодер YAML, `.yaml`/`.yml`, нормализация `map[any]any` | `gopkg.in/yaml.v3` | драйвер · §5.9 |
| `flecta/config/toml` | декодер TOML, даты как `time.Time` | `pelletier/go-toml/v2` | драйвер · §5.9 |
| `flecta/config/vault` | секреты HashiCorp Vault KV v1/v2: `Get`, `Watch`, `Props`, `Bind`, `Enable` | stdlib | модуль · вне §26 |

## Инструменты и примеры

| модуль (путь импорта) | что даёт | ключевые зависимости | статус |
| --- | --- | --- | --- |
| `cmd/flecta` | CLI: `flecta new`, `flecta doctor`, `flecta version`; собирается только на stdlib | stdlib | инструмент · вне §26 |
| `examples/scopes` | демонстрация `Scoped()`: синглтон + per-request компоненты | — | пример |
| `auth/examples/webapp` | полное приложение: web + auth + health + CORS + rate limit + SSE + upload + OpenAPI + metrics | `flecta/auth` | пример · §15 |
| `db/sqlite/examples/todo` | SQLite без DI: `db.Open`, миграции, зарегистрированный маппер, `QueryUsing` | `flecta/db/sqlite` | пример · §21 |

## Правила добавления драйвера

Новый драйвер — это отдельный Go-модуль (свой `go.mod`), который вызывает одну из
точек расширения ядра, объявляет секцию конфига и идемпотентный `Enable()`.

### Register: точка регистрации

| что расширяем | функция регистрации | образец |
| --- | --- | --- |
| SQL-драйвер БД | `db.Register(name string, opener db.Opener)` | [db/sqlite/sqlite.go](../db/sqlite/sqlite.go) |
| формат конфига | `config.RegisterDecoder(ext string, d config.Decoder)` | [config/yaml/yaml.go](../config/yaml/yaml.go) |
| хранилище сессий auth | `auth.RegisterStore(name string, f auth.StoreFactory)` | [auth/storeredis/store.go](../auth/storeredis/store.go) |
| наблюдатель БД | `db.RegisterObserver(db.Observer)` | [web/metrics/metrics.go](../web/metrics/metrics.go) |
| наблюдатель кэша | `cache.RegisterObserver(cache.Observer)` | там же |
| наблюдатель HTTP-клиента | `httpc.RegisterObserver(httpc.Observer)` | там же |
| наблюдатель брокера | `broker.RegisterObserver(broker.Observer)` | там же |
| наблюдатель gRPC | `grpc.RegisterObserver(grpc.Observer)` | `grpc.MetricsObserver(reg)` |
| middleware web | `web.RegisterMiddleware(id, mw, web.After(...))` | [auth/auth.go](../auth/auth.go) |
| брокер | реестра нет: реализуйте `broker.Broker` и зарегистрируйте компонент | [broker/kafka/kafka.go](../broker/kafka/kafka.go) |
| драйвер кэша | реестра нет: реализуйте `cache.Cache` и зарегистрируйте компонент | [cache/memory/memory.go](../cache/memory/memory.go) |

SQL-драйвер целиком — 20 строк (это и есть контракт `db.Opener`):

```go
func Enable() {
	once.Do(func() {
		db.Register("mini", func(_ context.Context, cfg *db.Connection) (*sql.DB, db.Dialect, error) {
			handle, err := sql.Open("mini-driver", cfg.DSN)
			if err != nil {
				return nil, nil, err
			}
			return handle, db.QuestionDialect("mini", false, true), nil
		})
	})
}
```

Открытие пула, `Ping`, лимиты (`max_open`, `max_idle`, `conn_max_lifetime`) и
health-check делает `flecta/db`; драйвер только отдаёт `*sql.DB` и диалект.
Проверить драйвер можно контрактным тестом `drivertest.Run(t, d)`.

### dialect: различия SQL

`db.Dialect` — пять методов; для типового драйвера достаточно готовых значений
`db.QuestionDialect(name, returning, lastInsert)` или `db.DollarDialect(name)`
(это `db.BaseDialect`):

```go
type Dialect interface {
	Name() string
	Placeholder(n int) string // 1-based
	SupportsSavepoints() bool
	SupportsReturning() bool
	SupportsLastInsertID() bool
}
```

`Name()` — не косметика: по нему выбираются специальные пути.

| `Name()` | что включает |
| --- | --- |
| `postgres` | `db.DollarDialect`; миграции — `pg_advisory_lock`; outbox — `FOR UPDATE SKIP LOCKED` |
| `sqlite` | `db.QuestionDialect("sqlite", true, true)`; миграции — `BEGIN IMMEDIATE` |
| `mysql` | `db.QuestionDialect("mysql", false, true)`; outbox — MySQL-DDL |
| любой другой | работает в `db`, но `migrate.New` вернёт `ErrUnknownDialect`, а outbox возьмёт SQLite-DDL |

`migrate` поддерживает только `postgres` и `sqlite`
([db/migrate/migrate.go](../db/migrate/migrate.go)); `outbox.Migrate` — `postgres`,
`mysql` и `sqlite` ([outbox/outbox.go](../outbox/outbox.go)).

### Section: секция конфига

Правила, по которым секция ведёт себя как встроенные:

1. **Тип и путь.** Имя типа без суффикса `Section`/`Config`/`Options`/`Opts` даёт
   модуль пути: `HTTPSection` → `flecta.http`. Тип с именем просто `Section`
   (как в `db`, `auth`, `grpc`, `outbox`, `health`) требует явного пути:
   `flecta.Config[Section](flecta.Path("outbox"))`.
2. **Теги.** Поля — `json:"..."`; дефолт — `default:"..."`; валидация —
   `validate:"required,min=1s,oneof=..."`; секреты — `config.Secret`.
3. **Вложенность.** Структура вложенных секций (например `flecta.http.tls`) —
   обычные вложенные структуры; strict-декодирование отвергает незнакомый ключ
   внутри секции.
4. **Не кладите секцию внутрь чужой.** Поэтому `flecta.cors`, `flecta.ratelimit`,
   `flecta.metrics` — секции верхнего уровня, а не поля `flecta.http`.
5. **Путь в DI.** `flecta.Config[Section](flecta.Path("kafka"))` регистрирует секцию
   и делает её компонентом; `Private()` скрывает её от чужих пакетов.

### Enable и Module: регистрация в DI

Каждый модуль экспортирует `Module(...) flecta.Component` (stateless-бандл для
`flecta.New(...)` без глобального состояния) и `Enable(...)` — обёртку над
`flecta.UseOnce(...)` для `main`. Требования:

- **идемпотентность** через `flecta.UseOnce(moduleKey{}, Module(...))`
  (повторный вызов ничего не добавляет, а `flecta.ResetRegistry()` в тестах
  сбрасывает регистрацию);
- **никаких вариативных конструкторов**: DI не поддерживает `func(...T)`, поэтому
  обёртка (так сделано в grpc, kafka, nats, otel):

```go
flecta.Use(
	flecta.Config[Section](flecta.Path("kafka")),
	flecta.Of(newFromSection), // func(ctx context.Context, cfg *Section) (*Broker, error)
)
```

- **секция + конструктор**: `flecta.Use(flecta.Config[Section](...), flecta.Of(New))`;
- **никакой сети на этапе регистрации**: подключение к БД/брокеру/Redis происходит в
  конструкторе при `Build` — так ошибка конфигурации видна до запуска;
- **middleware-модули** вместо ручной вставки реализуют `web.MiddlewareProvider`
  (`Middleware() Middleware` + опционально `MiddlewarePriority() int`): сервер
  вставит их сам, отсортировав по приоритету (CORS 10, OTel 15, rate limit 20,
  `auth` — после `scope`).

Шаблон полного драйвера:

```go
var enableOnce sync.Once

// Enable регистрирует секцию flecta.mini и компонент *Client.
func Enable() {
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[Section](flecta.Path("mini")),
			flecta.Of(New), // func(cfg *Section) (*Client, error)
		)
	})
}
```

Если драйверу нужен доступ к уже собранному графу — принимайте зависимости
параметрами конструктора (`*db.DB`, `*slog.Logger`, `*di.Container`, `*events.Bus`),
а не ищите их глобально.

## Версионирование модулей

- **Один репозиторий — много модулей.** Корневой `go.mod`
  (`github.com/baibeicha/flecta`) не имеет зависимостей; каждый подмодуль объявляет
  свой путь (`.../db/sqlite`, `.../auth/oidc`…) и свой набор `require`.
- **Теги — по путям модулей.** Для multi-module репозитория Go требует теги вида
  `db/sqlite/v1.2.3`, `auth/v1.2.3`; корневой модуль тегируется как `v1.2.3`.
  Сейчас публичных тегов нет: CLI пишет в `go.mod` нового проекта
  `github.com/baibeicha/flecta v0.1.0`
  ([internal/cli/new.go](../internal/cli/new.go), константа `DefaultFlectaVersion`).
- **Локальная разработка — `replace`.** В каждом подмодуле есть
  `replace github.com/baibeicha/flecta => ../..` (у `grpc` — ещё и
  `.../auth => ../auth`). Эти `replace` действуют только при сборке самого
  подмодуля: при подключении как зависимости они игнорируются, поэтому приложению
  нужны свои `replace` (см.
  [quickstart.md](quickstart.md#3-конфигурация-yaml)).
- **`go.work`.** Рабочее пространство репозитория перечисляет **25 модулей**, включая
  `config/vault`, `config/consul`, `web/ratelimit/redis`, `web/websocket`, `db/sqlite`,
  `goatui` и `examples/microservices`; `scripts/test.ps1` берёт список из `go work edit -json`,
  поэтому проверяются все модули.
- **Совместимость.** Все модули требуют `go 1.27.5`. До 1.0 минорные версии могут
  ломать API: `flecta` не обещает semver раньше `v1.0.0`. Внутри репозитория
  подмодули ссылаются друг на друга версией `v0.0.0` + `replace`; при публикации
  версии синхронизируются по тегам.
- **Проверка.** `go vet` + `go test -race` по каждому модулю; контракт SQL-драйвера —
  `db/drivertest`, интеграционные тесты — под `FLECTA_TEST_*`
  (`FLECTA_TEST_POSTGRES_DSN`, `FLECTA_TEST_MYSQL_DSN`, `FLECTA_TEST_REDIS_ADDR`,
  `FLECTA_TEST_RABBITMQ_URL`, `FLECTA_TEST_MONGO_URI`, `FLECTA_TEST_KAFKA_BROKERS`,
  `FLECTA_TEST_NATS_URL`), иначе skip.
