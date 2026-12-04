# Пакет `db`

`import "github.com/baibeicha/flecta/db"`

Пакет `db` предоставляет доступ к SQL-базам данных для `flecta`: пул соединений, generics-запросы, маппинг строк, именованные параметры, ленивые итераторы, пакетную вставку, таймауты запросов, транзакции с savepoint'ами, несколько именованных соединений и наблюдение за запросами через `Observer`.

## Константы и переменные

- `const DefaultQueryTimeout = 30 * time.Second` — таймаут запросов по умолчанию, применяемый если `Section.QueryTimeout` равен нулю или не задан.
- `var ErrNoRows = fmt.Errorf("db: %w", sql.ErrNoRows)` — возвращается методами `QueryOne` и `QueryUsingOne`, если строки не найдены (совпадает с `db.ErrNoRows` и `sql.ErrNoRows` через `errors.Is`).

## Конфигурация

### `Connection`

Параметры одного соединения с базой данных.

| Поле | Тип | Теги / По умолчанию | Описание |
| :--- | :--- | :--- | :--- |
| `Driver` | `string` | `json:"driver" validate:"required"` | Имя драйвера (например, `"sqlite"`, `"postgres"`, `"mysql"`). |
| `DSN` | `config.Secret` | `json:"dsn" validate:"required"` | Строка подключения; маскируется в логах/дампах, исходное значение доступно через `Reveal()`. |
| `MaxOpen` | `int` | `json:"max_open" default:"20"` | Максимум открытых соединений в пуле. |
| `MaxIdle` | `int` | `json:"max_idle" default:"10"` | Максимум простаивающих соединений в пуле. |
| `ConnMaxLifetime` | `time.Duration` | `json:"conn_max_lifetime" default:"30m"` | Максимальное время жизни соединения. |
| `AllowInsecureDSN` | `bool` | `json:"allow_insecure_dsn"` | Разрешает DSN без обязательного TLS (`sslmode=disable/prefer/allow` для PostgreSQL, `tls=false/skip-verify/preferred` для MySQL). Только для разработки и локальных баз. |

### `Section`

Секция конфига `flecta.db`. Поддерживает одиночный режим (`Driver`/`DSN` на верхнем уровне) и мульти-режим (карта `Connections`).

| Поле | Тип | Теги / По умолчанию | Описание |
| :--- | :--- | :--- | :--- |
| `Driver` | `string` | `json:"driver"` | Имя драйвера в одиночном режиме. |
| `DSN` | `config.Secret` | `json:"dsn"` | DSN в одиночном режиме. |
| `MaxOpen` | `int` | `json:"max_open" default:"20"` | Максимум открытых соединений. |
| `MaxIdle` | `int` | `json:"max_idle" default:"10"` | Максимум простаивающих соединений. |
| `ConnMaxLifetime` | `time.Duration` | `json:"conn_max_lifetime" default:"30m"` | Максимальное время жизни соединения. |
| `SlowQuery` | `time.Duration` | `json:"slow_query" default:"0"` | Порог логирования медленных запросов (`0` отключает). |
| `QueryTimeout` | `time.Duration` | `json:"query_timeout" default:"30s"` | Таймаут для запросов без дедлайна контекста (`0` — `DefaultQueryTimeout`, `< 0` отключает). |
| `AllowInsecureDSN` | `bool` | `json:"allow_insecure_dsn"` | См. `Connection.AllowInsecureDSN`. |
| `Connections` | `map[string]*Connection` | `json:"connections"` | Карта именованных соединений для мульти-режима. |

## Диалекты и драйверы

### `Dialect`

Интерфейс, описывающий различия SQL-диалектов.

```go
type Dialect interface {
	Name() string
	Placeholder(n int) string // 1-based индекс аргумента
	SupportsSavepoints() bool
	SupportsReturning() bool
	SupportsLastInsertID() bool
}
```

### `BaseDialect`

Готовая базовая реализация `Dialect` для драйверов.

| Поле | Тип | Описание |
| :--- | :--- | :--- |
| `DialectName` | `string` | Имя диалекта. |
| `PlaceholderFn` | `func(n int) string` | Функция, возвращающая плейсхолдер для 1-based индекса `n`. |
| `Savepoints` | `bool` | Поддержка savepoint'ов. |
| `Returning` | `bool` | Поддержка `RETURNING`. |
| `LastInsert` | `bool` | Поддержка `LastInsertId`. |

Методы: `Name() string`, `Placeholder(n int) string`, `SupportsSavepoints() bool`, `SupportsReturning() bool`, `SupportsLastInsertID() bool`.

### Конструкторы диалектов и регистрация

- `func QuestionDialect(name string, returning, lastInsert bool) BaseDialect` — создаёт диалект с плейсхолдерами `?` и поддержкой savepoint'ов.
- `func DollarDialect(name string) BaseDialect` — создаёт диалект с плейсхолдерами `$n`, поддержкой savepoint'ов, `RETURNING` и `LastInsert: false`.
- `type Opener func(ctx context.Context, cfg *Connection) (*sql.DB, Dialect, error)` — функция открытия пула и получения диалекта.
- `func Register(name string, opener Opener)` — регистрирует драйвер (вызывается пакетами `db/sqlite`, `db/postgres`, `db/mysql`).

## Опции и интеграция с DI

- `type Option func(*options)` — настраивает модуль/открытие соединений.
- `func StrictColumns() Option` — включает ошибку на неизвестные колонки при автоматическом маппинге структур.
- `func WithQueryTimeout(d time.Duration) Option` — задаёт таймаут запросов для `Exec`, `Query`, `QueryUsing`, `QueryIter` и методов `Tx`, если у контекста нет дедлайна (`<= 0` отключает, перекрывая `Section.QueryTimeout`).
- `func Module(opts ...Option) flecta.Component` — возвращает stateless-компонент, регистрирующий `Section` (`flecta.db`), `*db.Manager` и `*db.DB` (соединение `"default"`).
- `func ModuleMulti(opts ...Option) flecta.Component` — возвращает stateless-компонент только с `Section` (`flecta.db`) и `*db.Manager`.
- `func Enable(opts ...Option)` — идемпотентно регистрирует `Module(opts...)` до вызова `flecta.ResetRegistry`.
- `func EnableMulti(opts ...Option)` — идемпотентно регистрирует `ModuleMulti(opts...)` до вызова `flecta.ResetRegistry`.

## `DB`

`type DB struct { *sql.DB; ... }` — обёртка над `*sql.DB` с диалектом, таймаутами, логированием медленных запросов, наблюдателями и generics-методами.

### Жизненный цикл и метаданные

- `func Open(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*DB, error)` — открывает одно соединение `"default"` напрямую без DI.
- `func (d *DB) Name() string` — возвращает имя соединения.
- `func (d *DB) Dialect() Dialect` — возвращает диалект открытой базы.
- `func (d *DB) Health(ctx context.Context) error` — проверяет соединение (ping).
- `func (d *DB) Close() error` — идемпотентно закрывает пул.
- `func (d *DB) Shutdown(ctx context.Context) error` — закрывает пул при остановке DI-контейнера.

### Выполнение и запросы

Все методы выполнения и запросов поддерживают `db.Named` как единственный аргумент (`map[string]any`) для замены `:name` на плейсхолдеры диалекта.

- `func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)` — выполняет запрос.
- `func (d *DB) Query[T any](ctx context.Context, query string, args ...any) ([]T, error)` — выполняет запрос с зарегистрированным `RowMapper[T]` или автоматическим маппингом.
- `func (d *DB) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error)` — выполняет запрос с явным `RowMapper[T]`.
- `func (d *DB) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error)` — возвращает первую строку или `db.ErrNoRows`.
- `func (d *DB) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error)` — `QueryOne` с явным `RowMapper[T]`.
- `func (d *DB) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error]` — лениво выполняет запрос и возвращает итератор по строкам.
- `func (d *DB) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error]` — лениво выполняет запрос с явным `RowMapper[T]`.
- `func (d *DB) InsertBatch(ctx context.Context, table string, columns []string, rows [][]any) (int64, error)` — вставляет `rows` multi-row `INSERT`'ами, разбивая на чанки по лимиту параметров диалекта (999 для SQLite, 65535 для PostgreSQL/MySQL), каждый чанк в отдельной транзакции. Проверяет `table` и `columns` по строгому шаблону идентификаторов.
- `func (d *DB) Tx(ctx context.Context, fn func(*Tx) error) error` — выполняет `fn` в транзакции (коммит при `nil`, откат при ошибке или панике).

## `Tx`

`type Tx struct { ... }` — транзакция с поддержкой вложенных savepoint'ов.

- `func (t *Tx) Depth() int` — возвращает уровень вложенности (`0` для корневой транзакции).
- `func (t *Tx) Nested(ctx context.Context, fn func(*Tx) error) error` — выполняет `fn` внутри `SAVEPOINT` (глубина до 32); откатывает и освобождает savepoint при ошибке или панике.
- `func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)` — выполняет запрос в транзакции.
- `func (t *Tx) Query[T any](ctx context.Context, query string, args ...any) ([]T, error)` — выполняет запрос в транзакции.
- `func (t *Tx) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error)` — выполняет запрос с явным `RowMapper[T]` в транзакции.
- `func (t *Tx) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error)` — возвращает первую строку или `db.ErrNoRows`.
- `func (t *Tx) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error)` — `QueryOne` с явным `RowMapper[T]`.
- `func (t *Tx) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error]` — лениво выполняет запрос в транзакции.
- `func (t *Tx) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error]` — лениво выполняет запрос с явным `RowMapper[T]` в транзакции.

## `Manager`

`type Manager struct { ... }` — открывает и хранит несколько именованных соединений `*DB`.

- `func NewManager(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*Manager, error)` — открывает все соединения из `Section`.
- `func (m *Manager) DB(name string) (*DB, error)` — возвращает соединение по имени.
- `func (m *Manager) Default() (*DB, error)` — возвращает соединение `"default"`.
- `func (m *Manager) Names() []string` — возвращает отсортированный список имён соединений.
- `func (m *Manager) Health(ctx context.Context) error` — проверяет все соединения.
- `func (m *Manager) Close() error` — идемпотентно закрывает все соединения.
- `func (m *Manager) Shutdown(ctx context.Context) error` — закрывает все соединения при остановке DI-контейнера.

## Маппинг строк и именованные параметры

- `type Named map[string]any` — именованные параметры запроса (`:name` переписывается в плейсхолдеры диалекта).
- `type Row interface { Columns() ([]string, error); Scan(dest ...any) error }` — интерфейс строки результата (реализуется `*sql.Rows`).
- `type RowMapper[T any] interface { Map(ctx context.Context, row Row) (T, error) }` — преобразует `Row` в `T`.
- `type MapperFunc[T any] func(ctx context.Context, row Row) (T, error)` — адаптер функции к `RowMapper[T]` через `Map(ctx context.Context, row Row) (T, error)`.
- `func RegisterMapper[T any](m RowMapper[T])` — регистрирует пользовательский маппер для `T`.
- `func MapperRegistered[T any]() bool` — сообщает, зарегистрирован ли маппер для `T`.

## Наблюдение

- `type Event struct` — событие выполнения запроса:
  - `DB string` — имя соединения.
  - `Op string` — `"query"` или `"exec"`.
  - `Query string` — нормализованный SQL (литералы заменены на `?`, длина ограничена 256 символами).
  - `Duration time.Duration` — длительность выполнения.
  - `Err error` — ошибка выполнения, если возникла.
- `type Observer interface { Observe(ctx context.Context, ev Event) }` — получает события запросов.
- `type ObserverFunc func(ctx context.Context, ev Event)` — адаптер функции к `Observer` через `Observe(ctx context.Context, ev Event)`.
- `func RegisterObserver(o Observer)` — регистрирует глобального наблюдателя для последующих соединений.
