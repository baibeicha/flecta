# Быстрый старт

Пошаговое введение в flecta: от установки тулчейна до Docker-образа. Все фрагменты
кода взяты из реальных примеров и пакетов репозитория (ссылки на источники указаны
рядом) и рабочие, но не всегда самостоятельные файлы: импорты показаны только там,
где они важны для смысла.

Оглавление:

- [1. Требования](#1-требования)
- [2. CLI: сборка и scaffold](#2-cli-сборка-и-scaffold)
- [3. Конфигурация YAML](#3-конфигурация-yaml)
- [4. DI-компоненты: Of / Auto / Value / Config](#4-di-компоненты-of--auto--value--config)
- [5. HTTP: роуты, биндинг, ошибки, гейты](#5-http-роуты-биндинг-ошибки-гейты)
- [6. База данных и миграции](#6-база-данных-и-миграции)
- [7. Кэш](#7-кэш)
- [8. Фоновые задачи и outbox](#8-фоновые-задачи-и-outbox)
- [9. gRPC](#9-grpc)
- [10. Наблюдаемость](#10-наблюдаемость)
- [11. Сборка в Docker](#11-сборка-в-docker)
- [12. Что проверить перед коммитом](#12-что-проверить-перед-коммитом)

## 1. Требования

- **Go 1.27+.** Все `go.mod` репозитория объявляют `go 1.27`; используются
  generic-методы, `iter.Seq` и `encoding/json/v2`.
- Windows, Linux или macOS. Команды ниже — POSIX-shell; на Windows меняйте пути.
- Для драйверов БД/брокеров внешние сервисы не обязательны: SQLite и in-memory
  брокер работают локально.

Проверка тулчейна встроенной командой (проверяет `go` в `PATH`, версию и признак
рабочего пространства):

```sh
go run ./cmd/flecta doctor
```

## 2. CLI: сборка и scaffold

CLI живёт в [cmd/flecta/main.go](../cmd/flecta/main.go), реализация — в
[internal/cli](../internal/cli/cli.go), собирается только на stdlib.

```sh
go build ./cmd/flecta        # или: go run ./cmd/flecta ...
```

Команды: `new`, `doctor`, `version`; коды возврата `0`/`1`/`2` (см. `flecta help`).

Создание проекта:

```sh
go run ./cmd/flecta new demo --local .
cd demo
```

Что делает `new` ([internal/cli/new.go](../internal/cli/new.go)):

| флаг | значение по умолчанию | назначение |
| --- | --- | --- |
| `--dir D` | `.` | родительский каталог проекта |
| `--module PATH` | имя проекта | путь модуля в `go.mod` |
| `--local PATH` | — | локальный checkout flecta: добавляет `replace` |
| `--force` | `false` | писать в непустой каталог |

Создаются `go.mod`, `main.go`, `config.yaml`, `Dockerfile`, `README.md`,
`.gitignore`, `Makefile`. `main.go` — рабочий каркас: web + health + lifecycle
(шаблон [internal/cli/templates.go](../internal/cli/templates.go)):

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

type App struct{}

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

Запуск и проверка:

```sh
go run .
curl http://localhost:8080/hello
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
```

`lifecycle.Run` собирает приложение с таймаутом (по умолчанию 30s), ждёт
`SIGINT`/`SIGTERM` и останавливает с таймаутом; опции — `lifecycle.WithBuildTimeout`,
`lifecycle.WithStopTimeout`, `lifecycle.WithSignals`, `lifecycle.WithLogger`
([lifecycle/lifecycle.go](../lifecycle/lifecycle.go)).

## 3. Конфигурация YAML

Ядро читает JSON; YAML и TOML — отдельные модули-драйверы. Чтобы `config.yaml`
начал читаться, добавьте зависимость и пустой импорт (так же это описано в
README, который генерирует `flecta new`):

```go
import _ "github.com/baibeicha/flecta/config/yaml"
```

Пока публичного релиза нет, допишите в `go.mod` руками (или `go mod edit -require=...`)
и `require`, и `replace` — на сам flecta и на подмодуль: у подмодуля свой `go.mod`,
а его собственный `replace` при использовании как зависимости игнорируется.

```text
require (
	github.com/baibeicha/flecta v0.1.0
	github.com/baibeicha/flecta/config/yaml v0.0.0
)

replace (
	github.com/baibeicha/flecta => ../flecta
	github.com/baibeicha/flecta/config/yaml => ../flecta/config/yaml
)
```

`config.yaml` с секциями фреймворка (ключи — под `flecta`, иерархия — та же, что у
структур секций):

```yaml
flecta:
  http:
    addr: ":8080"
    log_routes: true
  log:
    level: info
    format: text
  health:
    live_path: /healthz
    ready_path: /readyz
  db:
    driver: sqlite
    dsn: "file:demo.db"
  cache:
    memory:
      max_entries: 10000
      default_ttl: 5m
```

Правила, которые важно знать:

- **Авто-дискавери.** Файл ищется в рабочем каталоге как `config.<ext>` (для
  зарегистрированных декодеров), затем `FLECTA_CONFIG`, профиль — `FLECTA_PROFILE`
  или `flecta.WithProfile(...)`; файл профиля — `config.<profile>.yaml`
  ([config/loader.go](../config/loader.go)).
- **Слои:** `default`-теги полей → файл → файл профиля → `flecta.Set(path, value)`
  (программный оверрайд — последний слой).
- **Strict.** Неизвестный ключ **внутри зарегистрированной секции** — ошибка с полным
  путём (`flecta.http.typo`); ключи под `flecta`, для которых нет секции, не
  проверяются, потому что секцию надо сначала зарегистрировать (`Config[...]()` или
  `Enable()` модуля). `flecta.Lenient()` отключает strict.
- **Плейсхолдеры.** `${flecta.http.addr}`, `${HOST:localhost}`, вложенные дефолты,
  `$${` — литерал. Источники: дерево конфига → env → env без префикса `flecta.`
  в SCREAMING_SNAKE → default.
- **Секреты.** `config.Secret` маскируется в `fmt`, `slog`, JSON и `DumpConfig`.
- **Имя секции.** По умолчанию путь выводится из имени типа: `HTTPSection` → `http`,
  `DBConfig` → `db`. Тип с именем просто `Section` (он есть в `db`, `auth`, `grpc`,
  `outbox`, `metrics`…) требует явного `flecta.Path("...")` — так это делают сами
  модули, например `db.Enable()` регистрирует `Config[Section](Path("db"))`.

Посмотреть эффективный конфиг и шаблон:

```go
_ = flecta.WriteExample(os.Stdout) // шаблон по зарегистрированным секциям
_ = flecta.DumpConfig(os.Stdout)   // после всех слоёв, секреты замаскированы
```

## 4. DI-компоненты: Of / Auto / Value / Config

Компонент — это конструктор, тип или готовое значение. Регистрация — в `main`
(`flecta.New`/`flecta.Run`) или в `init` пакета (`flecta.Use`).

### Of — конструктор

```go
// OrderRepo зависит от пула БД: зависимость приходит параметром.
type OrderRepo struct {
	DB *db.DB
}

func NewOrderRepo(d *db.DB) *OrderRepo { return &OrderRepo{DB: d} }

// Audit — обычный компонент без зависимостей.
type Audit struct{}

func NewAudit() *Audit { return &Audit{} }

app := flecta.New(flecta.Of(NewOrderRepo))
```

Допустимые формы: `func(deps...) (T, error)` и `func(deps...) (A, B, error)`;
`context.Context` в параметрах — build-контекст, его не надо регистрировать;
`*slog.Logger`, `*events.Bus`, `events.Emitter` — встроенные компоненты.

Интерфейсы биндятся автоматически по единственному реализатору; если реализаторов
несколько, нужен `flecta.Primary()`, иначе — ошибка `ErrAmbiguous`. Все
реализаторы собираются в `[]I`.

### Auto — поля с тегами

```go
type OrderService struct {
	Repo  *OrderRepo `inject:""`                               // по типу
	Audit *Audit     `inject:"optional"`                       // может отсутствовать
	Debug bool       `value:"${DEBUG:false}"`                  // из конфига/env
	Addr  string     `value:"${flecta.http.addr:localhost:8080}"`
}

app := flecta.New(
	flecta.Of(NewOrderRepo),
	flecta.Of(NewAudit),
	flecta.Auto[OrderService](),
)
```

Правила тегов: `inject` — зависимость графа, `value` — свойство (тот же движок
плейсхолдеров, применяется после конструктора), `inject:"-"` — пропустить,
`inject:"primary"` — по имени, `inject:"optional"` — необязательная зависимость.
Два тега на одном поле и тег на неэкспортируемом поле — ошибка. Пример с
`inject`/`Init`/`Shutdown` — [examples/scopes/main.go](../examples/scopes/main.go).

### Value и Config

```go
// Готовое значение под его точным типом.
type Build struct {
	Version string
	Commit  string
}

app := flecta.New(
	flecta.Value(Build{Version: "1.0.0", Commit: "dev"}),
	flecta.Config[log.LogSection](), // секция flecta.log
)
```

`Config[T]()` регистрирует секцию: путь — `flecta.<модуль>` (или явный
`flecta.Path("...")`), поля — по `json`-тегам, значения по умолчанию — тег
`default`, валидация — `validate` и/или метод `Validate() error`. Публичные секции
доступны всем, `flecta.Private()` скрывает секцию от чужих пакетов.

### Жизненный цикл и диагностика

`Init(ctx) error` вызывается после сборки в топологическом порядке, `Shutdown(ctx) error`
— строго в обратном. Оба метода необязательны:

```go
func (s *OrderService) Init(ctx context.Context) error {
	return s.Repo.Migrate(ctx)
}

func (s *OrderService) Shutdown(ctx context.Context) error {
	return s.Repo.Flush(ctx)
}
```

Диагностика графа:

```go
if err := app.Build(ctx); err != nil {
	return err // ошибка содержит цепочку и места регистрации file:line
}
fmt.Println(app.Container().Graph()) // mermaid для ревью
```

`Container().Validate()` проходит граф без вызова конструкторов — но только у
собранного приложения (`App.Container()` возвращает контейнер после `Build`).

## 5. HTTP: роуты, биндинг, ошибки, гейты

Включение:

```go
web.Enable() // регистрирует секцию flecta.http и *web.Server, идемпотентно
```

Маршруты описывает компонент, реализующий `web.Routable`
(`Routes(*web.Router)`); сервер сам находит такие компоненты в контейнере при
`Init`:

```go
type API struct{}

func (API) Routes(r *web.Router) {
	// 4 формы хендлера: func(ctx) error, func(ctx, *In) error,
	// func(ctx) (Out, error), func(ctx, *In) (Out, error).
	r.GET("/users/{id}", func(ctx context.Context, in *userIn) (map[string]string, error) {
		return map[string]string{"id": in.ID}, nil
	})

	// Третий аргумент — middleware маршрута (гейт работает при подключённом auth).
	r.POST("/users", createUser, web.HasRole("admin"))

	// Группа: общий префикс и middleware для всех вложенных маршрутов.
	admin := r.Group("/admin", web.HasRole("admin"))
	admin.GET("/stats", func(context.Context) (map[string]int, error) {
		return map[string]int{"users": 0}, nil
	})
}
```

Входная структура биндится по тегам (источник — [web/bind_test.go](../web/bind_test.go)):

```go
type userIn struct {
	ID string `path:"id"`
}

type listIn struct {
	Page  int      `query:"page" default:"1" validate:"min=1"`
	Limit int      `query:"limit" default:"20" validate:"max=100"`
	Tags  []string `query:"tag"`
	Sort  string   `query:"sort" default:"id" validate:"oneof=id name"`
}

type createIn struct {
	Body struct {
		Name string `json:"name" validate:"required"`
		Age  int    `json:"age" validate:"min=18"`
	} `body:""`
}
```

Поддерживаются `path`, `query` (включая repeated), `header`, `cookie`, `body:""`
(strict JSON) и `file:"name"` для multipart. Конверсии — те же, что у конфига
(`time.Duration`, `url.URL`, `netip.Addr`, `TextUnmarshaler`), плюс `default:""` и
`validate:""`.

Ответы и ошибки:

| что вернул хендлер | ответ |
| --- | --- |
| `error` (nil) | `204 No Content` |
| значение, `error` | `200` + JSON |
| `web.ResponseBody` | заданные статус, тело, заголовки (`web.JSON`, `web.Created`, `web.NoContent`, `web.Message`) |
| `web.Result` | полностью кастомная запись в `http.ResponseWriter` |
| `*web.Error` | статус и JSON-ошибка (`web.BadRequest`, `web.NotFound`, `web.Unauthorized`, `web.Forbidden`, `web.Conflict`, `web.StatusError`) |

```go
func createUser(ctx context.Context, in *createIn) (web.ResponseBody, error) {
	if in.Body.Age < 18 {
		return web.ResponseBody{}, web.BadRequest("too young")
	}
	return web.Created("/api/users/42", map[string]string{"id": "42"}), nil
}
```

Гейты — обычные middleware: `web.HasRole`, `web.HasAnyRole`, `web.HasAuthority`,
`web.HasAnyAuthority`, `web.HasScope`. Аноним → 401, нехватка прав → 403. Паника в
хендлере превращается в 500 middleware `recover`; `NotFound`/`MethodNotAllowed`
настраиваются через `SetNotFound`/`SetMethodNotAllowed`.

Middleware и группы:

```go
func (API) Routes(r *web.Router) {
	mw := func(next http.Handler) http.Handler { return next }
	r.Use(mw)                          // в конец цепочки
	r.UseAfter(web.MWScope, mw)        // сразу после встроенного scope
	r.RegisterMiddleware("custom", mw) // по id
}
```

Встроенные id: `recover`, `request-id`, `access-log`, `scope`, `client-ip`,
`body-limit`, `auth`. Модули (CORS, rate limit, метрики, OTel) вставляются
автоматически: компонент реализует `web.MiddlewareProvider`, а порядок задаёт
`MiddlewarePriority()`.

Секция `flecta.http` (тип `web.HTTPSection`): `addr` (`:8080`), `tls_cert`/`tls_key`,
`tls_min_version`, таймауты (`read_timeout` 5s, `write_timeout` 10s, `idle_timeout`
60s, `shutdown_timeout` 10s), `max_body_bytes` (1 MiB), `base_path`, `log_routes`,
`pprof`, `pprof_prefix`, `trusted_proxies`.

## 6. База данных и миграции

### Через DI (рекомендуется)

```go
import (
	"embed"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/migrate"
	"github.com/baibeicha/flecta/db/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

func main() {
	db.Enable()                          // секция flecta.db, *db.Manager и *db.DB
	sqlite.Enable()                      // драйвер "sqlite"
	migrate.Enable(migrations, "migrations") // миграции в Init компонента

	web.Enable()
	health.Enable()

	app := flecta.New(flecta.Of(NewOrderRepo))
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

Секция `flecta.db`: `driver`, `dsn` (`config.Secret`, в логах/дампах —
`[REDACTED]`), `max_open` (20), `max_idle` (10), `conn_max_lifetime` (30m),
`slow_query`, `query_timeout` (30s; `-1` отключает ограничение),
`allow_insecure_dsn` (false) и `connections` для нескольких БД
(`db.EnableMulti()` + `*db.Manager`). Драйверы: `sqlite.Enable()`,
`postgres.Enable()` (требует `sslmode=verify-full|verify-ca|require`),
`mysql.Enable()` (требует `tls=true` или именованный TLS-конфиг). Mongo —
`mongo.Enable()`: `Section{uri, database, timeout, max_time}`; для
не-loopback URI нужен `mongodb+srv://` или `tls=true`, иначе — ошибка (снять
можно `allow_insecure: true`).

### Модель и запросы

```go
type User struct {
	ID    int64  `db:"id"`
	Email string `db:"email"`
}

// Авто-маппинг по тегам db:"col" (план строится один раз и кэшируется).
users, err := d.Query[User](ctx, `SELECT id, email FROM users WHERE id > :after ORDER BY id`,
	db.Named{"after": 0})

one, err := d.QueryOne[User](ctx, `SELECT id, email FROM users WHERE id = :id`, db.Named{"id": 1})
if errors.Is(err, db.ErrNoRows) { /* нет строки */ }

// Свой маппер на один запрос.
raw, err := d.QueryUsing[User](ctx,
	db.MapperFunc[User](func(_ context.Context, row db.Row) (User, error) {
		var u User
		err := row.Scan(&u.ID, &u.Email)
		return u, err
	}),
	`SELECT id, email FROM users`)
```

`db.Named` переписывается в `?`/`$n` по диалекту (`::cast`, литералы и комментарии
не трогаются); смешивать `:name` и `?` нельзя. `QueryIter[T]` даёт ленивый
`iter.Seq2[T, error]`, `InsertBatch` — multi-row INSERT.

### Транзакции и вложенность

```go
err := d.Tx(ctx, func(tx *db.Tx) error {
	if _, err := tx.Exec(ctx, `INSERT INTO users(email) VALUES (:email)`,
		db.Named{"email": "a@b.c"}); err != nil {
		return err
	}
	return tx.Nested(ctx, func(tx *db.Tx) error { // SAVEPOINT
		_, err := tx.Exec(ctx, `INSERT INTO audit(event) VALUES (:e)`, db.Named{"e": "user"})
		return err
	})
})
```

### Миграции

Файлы `0001_init.sql` (+ `.down.sql` игнорируются), sha256-checksum, таблица
`flecta_schema_migrations`, повторный запуск — no-op, изменённый checksum — ошибка.
Postgres берёт `pg_advisory_lock`, SQLite — `BEGIN IMMEDIATE`. Пример из
[db/sqlite/examples/todo/migrations/0001_init.sql](../db/sqlite/examples/todo/migrations/0001_init.sql):

```sql
CREATE TABLE todos (
    id    INTEGER PRIMARY KEY,
    title TEXT NOT NULL,
    done  BOOLEAN NOT NULL DEFAULT 0
);
```

### Без DI (как в примере todo)

Полный пример — [db/sqlite/examples/todo/main.go](../db/sqlite/examples/todo/main.go):
открытие пула, миграции, зарегистрированный маппер и `QueryUsing` без контейнера.

```go
sqlite.Enable()
db.RegisterMapper[Todo](todoMapper)

d, err := db.Open(ctx, &db.Section{
	Driver:  "sqlite",
	DSN:     "file:todo.db",
	MaxOpen: 1,
}, nil)
if err != nil {
	log.Fatal(err)
}
defer d.Close()

m, err := migrate.New(migrations, "migrations", d, nil)
if err != nil {
	log.Fatal(err)
}
if err := m.Init(ctx); err != nil { // применяет непримененные версии
	log.Fatal(err)
}
```

`db.RegisterMapper[T](m)` вызывается до старта: тогда `Query[T]` использует ваш
маппер вместо авто-маппера (`QueryUsing` приоритетнее реестра).

## 7. Кэш

Ядро `flecta/cache` — интерфейс и версионная инвалидация; драйверы отдельно.

```go
import (
	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/cache/memory"
)

func main() {
	memory.Enable() // секция flecta.cache.memory и компонент *memory.Cache
	// ...
}
```

Драйвер один на приложение: `memory.Enable()` **или** `redis.Enable()` (пакеты
`cache/memory` и `cache/redis`; оба регистрируют свой `*Cache`, поэтому при двух сразу
интерфейс `cache.Cache` станет неоднозначным — понадобится `flecta.Primary()`).

Использование с версиями — основная инвалидация: ключ содержит `tag:vN`, запись
делает `Bump`, новые чтения строят новый ключ, старые умирают по TTL:

```go
type UserService struct {
	DB    *db.DB        `inject:""`
	Cache *memory.Cache `inject:""`
}

func (s *UserService) Get(ctx context.Context, id int64) (User, error) {
	key, err := cache.VersionedKey(ctx, s.Cache, []string{"users"},
		cache.Key("users", "by_id", strconv.FormatInt(id, 10)))
	if err != nil {
		return User{}, err
	}
	return cache.GetOrLoad(ctx, s.Cache, key, time.Minute, func(ctx context.Context) (User, error) {
		return s.DB.QueryOne[User](ctx, `SELECT id, email FROM users WHERE id = :id`,
			db.Named{"id": id})
	})
}

func (s *UserService) Save(ctx context.Context, u User) error {
	if _, err := s.DB.Exec(ctx, `UPDATE users SET email = :email WHERE id = :id`,
		db.Named{"id": u.ID, "email": u.Email}); err != nil {
		return err
	}
	return s.Cache.Bump(ctx, "users") // старые ключи перестают читаться
}
```

`GetOrLoad` дедуплицирует параллельные промахи по одному ключу (singleflight).
Для произвольного SELECT есть `cached.Query[T](ctx, c, d, tags, ttl, sql, args...)`,
для репозитория — `cached.New[T](repo, cache, table, ttl)` (пакеты `cache/cached` и
`db/qb/repo`, отдельные модули). Ошибки кэша fail-open: чтение идёт в БД.

## 8. Фоновые задачи и outbox

Асинхронная работа в flecta строится на трёх кирпичах: шина событий
(`flecta/events`), брокер (`flecta/broker`) и transactional outbox
(`flecta/outbox`) для at-least-once доставки вместе с бизнес-транзакцией.

### Outbox

```go
func main() {
	db.Enable()
	sqlite.Enable()
	migrate.Enable(migrations, "migrations")

	app := flecta.New(
		flecta.Of(NewOrderService),
		flecta.Of(broker.NewMemory),                          // *broker.Memory → broker.Publisher
		flecta.Config[outbox.Section](flecta.Path("outbox")), // секция flecta.outbox
		flecta.Of(outbox.New),
	)
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

`outbox.Section` — тип с именем `Section`, поэтому путь задаётся явно
(`Path("outbox")`); поля — `table` (`flecta_outbox`), `batch` (100), `interval` (1s).

Запись сообщения в той же транзакции, что и бизнес-данные:

```go
type OrderService struct {
	DB     *db.DB         `inject:""`
	Outbox *outbox.Outbox `inject:""`
}

func (s *OrderService) Create(ctx context.Context, o Order) error {
	payload, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return s.DB.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO orders(id, total) VALUES (:id, :total)`,
			db.Named{"id": o.ID, "total": o.Total}); err != nil {
			return err
		}
		return s.Outbox.Add(ctx, tx, broker.Message{
			Topic: "orders.created",
			Key:   o.ID,
			Body:  payload,
		})
	})
}
```

Таблицу создаёт `Outbox.Migrate(ctx)` (Postgres/SQLite/MySQL) — вызовите её один раз
при старте, например из `Init` своего компонента. Публикацию ведёт фоновый цикл
`Start`/`Stop` (по `interval`), разово — `RunOnce(ctx)`. `Outbox.Init` запускает
цикл при сборке приложения; `Shutdown` у типа нет, поэтому для явной остановки
при остановке приложения оберните его компонентом с `Shutdown(ctx) error`,
вызывающим `Outbox.Stop(ctx)`.

### Брокер

In-memory драйвер — для тестов и монолитов (`broker.NewMemory()`): fan-out по
группам, competing consumers, retry и DLQ:

```go
sub, err := b.Subscribe(ctx, "orders.created", "billing",
	func(ctx context.Context, m broker.Message) error { /* ... */ },
	broker.Workers(4),
	broker.MaxRetries(3),
	broker.RetryDelay(time.Second),
	broker.WithDLQ("orders.created.dlq"),
)
defer sub.Close()
```

Внешние драйверы — отдельные модули: `kafka.Enable()`, `nats.Enable()`,
`rabbitmq.Enable()` (секции `flecta.kafka`, `flecta.nats`, `flecta.rabbitmq`).
JSON-хелперы — `broker.PublishJSON` / `broker.SubscribeJSON`. Мост в шину событий —
`broker/events`.

### Шина событий

```go
type OrderCreated struct{ ID string }

// Компонент с методом Handle подписывается автоматически в фазе Attach.
type Billing struct{}

func (Billing) Handle(ctx context.Context, e OrderCreated) error { return nil }

// ...и регистрируется как обычный компонент:
// flecta.Of(func() *Billing { return &Billing{} })

// Публикация: Emitter — встроенный компонент, отдаётся без регистрации.
type Publisher struct {
	Emitter events.Emitter `inject:""`
}

func (p *Publisher) Publish(ctx context.Context, e OrderCreated) error {
	return events.Emit(ctx, p.Emitter, e)
}
```

Ручная подписка: `bus.Subscribe(fn, events.Async(), events.Priority(10))`. Async —
bounded worker pool, порядок хендлеров внутри события сохраняется, ошибки идут в
`events.WithErrorHandler`; при переполнении очереди по умолчанию `Publish`
возвращает `events.ErrBackpressure`, а политика задаётся опцией шины
`events.OnBackpressure(events.BackpressureDrop)` или
`events.OnBackpressure(events.BackpressureBlock)`
([events/events.go](../events/events.go)).

## 9. gRPC

Модуль `flecta/grpc` — отдельный Go-модуль (нужен `replace`, как и для остальных
подмодулей).

```go
import (
	fgrpc "github.com/baibeicha/flecta/grpc"
	"google.golang.org/grpc"
)

func main() {
	web.Enable()
	fgrpc.Enable(fgrpc.WithVerifier(auth.Verify)) // auth-интерсептор (опционально)
	// ...
}
```

Секция `flecta.grpc`: `addr` (`:9090`), `reflection` (true), `health` (true),
`max_recv_msg_size`/`max_send_msg_size` (4 MiB), `tls` (cert/key/ca, `client_auth`),
`clients` — именованные подключения (`addr`, `timeout`, `retries`, `insecure`, `tls`).

Сервис регистрирует себя сам — компонент реализует `Routable`
(`Register(*grpc.Server)`, где `grpc` — `google.golang.org/grpc`):

```go
type Orders struct {
	pb.UnimplementedOrdersServer
}

func (o *Orders) Register(g *grpc.Server) { pb.RegisterOrdersServer(g, o) }
```

Клиент:

```go
mgr, err := fgrpc.NewManager(&fgrpc.Section{
	Clients: map[string]fgrpc.ClientConfig{
		"default": {Addr: "localhost:9090", Insecure: true},
	},
})
if err != nil {
	return err
}
defer mgr.Close()

conn, err := mgr.Default()
if err != nil {
	return err
}
client := pb.NewOrdersClient(conn)
```

Интерсепторы сервера идут в порядке `recover → request-id → access-log → metrics →
auth`; клиент пробрасывает `x-request-id`, Bearer (`Manager.SetTokenSource`) и
повторяет только `Unavailable`/`DeadlineExceeded` через `resilience.Policy`.
При включённом verifier на время RPC создаётся DI-scope, поэтому `auth.From(ctx)` и
`web.PrincipalFrom(ctx)` работают как в HTTP.

## 10. Наблюдаемость

Минимум для сервиса — метрики, health и структурные логи:

```go
import (
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/flecta/otel"
)

func main() {
	web.Enable()
	health.Enable()  // /healthz, /readyz + Registry проверок
	metrics.Enable() // /metrics (Prometheus text 0.0.4)
	otel.Enable()    // трейсинг; пустой endpoint = no-op

	// ...
}
```

```yaml
flecta:
  http:
    addr: ":8080"
    pprof: true
    pprof_prefix: /debug/pprof
  metrics:
    path: /metrics
    enabled: true
  health:
    live_path: /healthz
    ready_path: /readyz
  log:
    level: info
    format: text
    modules:
      http: warn
  otel:
    endpoint: localhost:4318
    service_name: demo
    sample_ratio: 0.1
```

> Про секцию `flecta.health` есть нюанс: в текущих исходниках её путь выводится из
> имени типа, поэтому ключи `flecta.health.*` пока не применяются и работают
> дефолтные `/healthz`/`/readyz`. Разбор и обход — в
> [observability.md](observability.md#health-и-readiness).

Своя проверка готовности: `/readyz` агрегирует зарегистрированные проверки и отдаёт
503 с деталями.

```go
// registerChecks вызывается после Build: у *health.Registry есть Add.
func registerChecks(app *flecta.App, d *db.DB) error {
	reg, err := app.Container().Resolve[*health.Registry]()
	if err != nil {
		return err
	}
	reg.Add("orders-db", d.Health) // Health(ctx) error
	return nil
}
```

Метрики, request-id, OTel, pprof и логи подробно разобраны в
[observability.md](observability.md).

## 11. Сборка в Docker

`flecta new` кладёт multi-stage `Dockerfile` (CGO выключен, статический бинарник,
непривилегированный пользователь) — [internal/cli/templates.go](../internal/cli/templates.go):

```dockerfile
# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.27-alpine AS build

WORKDIR /src

# Зависимости отдельным слоем: они меняются реже исходников.
COPY go.mod ./
RUN go mod download

COPY . .

# CGO выключен: получается статический бинарник без libc.
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags="-s -w" -o /out/app .

# ---- runtime stage ----
FROM alpine:3.21

RUN adduser -D -u 10001 app
WORKDIR /app

COPY --from=build /out/app /app/app
COPY config.yaml /app/config.yaml

USER app
EXPOSE 8080
ENTRYPOINT ["/app/app"]
```

```sh
docker build -t demo .
docker run --rm -p 8080:8080 demo
```

Если используются подмодули через `replace` на локальные пути, для сборки образа
понадобится либо `vendor/`, либо замена `replace` на версии из репозитория: пути
`../flecta` внутри контейнера не существуют. Проще всего — `go mod vendor` и строка
`COPY vendor/ /src/vendor/` в Dockerfile (сборка пойдёт с `-mod=vendor`).

## 12. Что проверить перед коммитом

```sh
go vet ./...
go test ./... -count=1
```

Для самого репозитория flecta (по каждому модулю из `go.work`):

```sh
pwsh ./scripts/test.ps1
```

Скрипт берёт список модулей из `go work edit -json`, запускает `go vet ./...` и
`go test -race -count=1 ./...` в каждом и печатает список упавших
([scripts/test.ps1](../scripts/test.ps1)).
