# Package `db`

`import "github.com/baibeicha/flecta/db"`

Package `db` provides SQL database access for `flecta`: connection pooling, generic queries, row mapping, named parameters, lazy iterators, batch inserts, query timeouts, transactions with savepoints, multiple named connections, and query observation via `Observer`.

## Constants and Variables

- `const DefaultQueryTimeout = 30 * time.Second` — default query timeout applied when `Section.QueryTimeout` is zero or unset.
- `var ErrNoRows = fmt.Errorf("db: %w", sql.ErrNoRows)` — returned by `QueryOne` and `QueryUsingOne` when no rows are found (matches both `db.ErrNoRows` and `sql.ErrNoRows` via `errors.Is`).

## Configuration

### `Connection`

Parameters for a single database connection.

| Field | Type | Tags / Default | Description |
| :--- | :--- | :--- | :--- |
| `Driver` | `string` | `json:"driver" validate:"required"` | Driver name (e.g., `"sqlite"`, `"postgres"`, `"mysql"`). |
| `DSN` | `config.Secret` | `json:"dsn" validate:"required"` | Data Source Name; masked in logs/dumps, raw value via `Reveal()`. |
| `MaxOpen` | `int` | `json:"max_open" default:"20"` | Maximum open connections in the pool. |
| `MaxIdle` | `int` | `json:"max_idle" default:"10"` | Maximum idle connections in the pool. |
| `ConnMaxLifetime` | `time.Duration` | `json:"conn_max_lifetime" default:"30m"` | Maximum lifetime of a connection. |
| `AllowInsecureDSN` | `bool` | `json:"allow_insecure_dsn"` | Allows DSN without mandatory TLS (`sslmode=disable/prefer/allow` for PostgreSQL, `tls=false/skip-verify/preferred` for MySQL). For development/local databases only. |

### `Section`

Configuration section `flecta.db`. Supports single-connection mode (top-level `Driver`/`DSN`) and multi-connection mode (`Connections` map).

| Field | Type | Tags / Default | Description |
| :--- | :--- | :--- | :--- |
| `Driver` | `string` | `json:"driver"` | Driver name in single-connection mode. |
| `DSN` | `config.Secret` | `json:"dsn"` | DSN in single-connection mode. |
| `MaxOpen` | `int` | `json:"max_open" default:"20"` | Maximum open connections. |
| `MaxIdle` | `int` | `json:"max_idle" default:"10"` | Maximum idle connections. |
| `ConnMaxLifetime` | `time.Duration` | `json:"conn_max_lifetime" default:"30m"` | Maximum connection lifetime. |
| `SlowQuery` | `time.Duration` | `json:"slow_query" default:"0"` | Threshold for logging slow queries (`0` disables). |
| `QueryTimeout` | `time.Duration` | `json:"query_timeout" default:"30s"` | Timeout for queries without a context deadline (`0` uses `DefaultQueryTimeout`, `< 0` disables). |
| `AllowInsecureDSN` | `bool` | `json:"allow_insecure_dsn"` | See `Connection.AllowInsecureDSN`. |
| `Connections` | `map[string]*Connection` | `json:"connections"` | Named connections map for multi-connection mode. |

## Dialects and Drivers

### `Dialect`

Interface describing SQL dialect differences.

```go
type Dialect interface {
	Name() string
	Placeholder(n int) string // 1-based argument index
	SupportsSavepoints() bool
	SupportsReturning() bool
	SupportsLastInsertID() bool
}
```

### `BaseDialect`

Reusable `Dialect` implementation for drivers.

| Field | Type | Description |
| :--- | :--- | :--- |
| `DialectName` | `string` | Dialect name. |
| `PlaceholderFn` | `func(n int) string` | Function returning the placeholder for 1-based index `n`. |
| `Savepoints` | `bool` | Whether savepoints are supported. |
| `Returning` | `bool` | Whether `RETURNING` is supported. |
| `LastInsert` | `bool` | Whether `LastInsertId` is supported. |

Methods: `Name() string`, `Placeholder(n int) string`, `SupportsSavepoints() bool`, `SupportsReturning() bool`, `SupportsLastInsertID() bool`.

### Dialect Constructors and Registration

- `func QuestionDialect(name string, returning, lastInsert bool) BaseDialect` — creates a dialect with `?` placeholders and savepoint support.
- `func DollarDialect(name string) BaseDialect` — creates a dialect with `$n` placeholders, savepoint support, `RETURNING` support, and `LastInsert: false`.
- `type Opener func(ctx context.Context, cfg *Connection) (*sql.DB, Dialect, error)` — function that opens a pool and returns its dialect.
- `func Register(name string, opener Opener)` — registers a driver opener (called by `db/sqlite`, `db/postgres`, `db/mysql`).

## Options and DI Integration

- `type Option func(*options)` — configures the `db` module/openers.
- `func StrictColumns() Option` — returns an error on unknown columns during automatic struct mapping.
- `func WithQueryTimeout(d time.Duration) Option` — sets query timeout for `Exec`, `Query`, `QueryUsing`, `QueryIter`, and `Tx` methods when context has no deadline (`<= 0` disables, overriding `Section.QueryTimeout`).
- `func Module(opts ...Option) flecta.Component` — returns a stateless component providing `flecta.db` `Section`, `*db.Manager`, and `*db.DB` (default connection).
- `func ModuleMulti(opts ...Option) flecta.Component` — returns a stateless component providing `flecta.db` `Section` and `*db.Manager` only.
- `func Enable(opts ...Option)` — registers `Module(opts...)` idempotently until `flecta.ResetRegistry`.
- `func EnableMulti(opts ...Option)` — registers `ModuleMulti(opts...)` idempotently until `flecta.ResetRegistry`.

## `DB`

`type DB struct { *sql.DB; ... }` — wraps `*sql.DB` with dialect awareness, timeouts, slow query logging, observers, and generic query methods.

### Lifecycle and Metadata

- `func Open(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*DB, error)` — opens a single `"default"` connection directly without DI.
- `func (d *DB) Name() string` — returns the connection name.
- `func (d *DB) Dialect() Dialect` — returns the dialect of the opened database.
- `func (d *DB) Health(ctx context.Context) error` — pings the database.
- `func (d *DB) Close() error` — closes the pool idempotently.
- `func (d *DB) Shutdown(ctx context.Context) error` — closes the pool on DI container shutdown.

### Execution and Queries

All query/exec methods support `db.Named` as a single argument (`map[string]any`) to rewrite `:name` parameters into dialect placeholders.

- `func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)` — executes a statement.
- `func (d *DB) Query[T any](ctx context.Context, query string, args ...any) ([]T, error)` — executes a query using a registered `RowMapper[T]` or automatic struct/scalar mapping.
- `func (d *DB) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error)` — executes a query using an explicit `RowMapper[T]`.
- `func (d *DB) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error)` — returns the first row or `db.ErrNoRows`.
- `func (d *DB) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error)` — `QueryOne` with an explicit `RowMapper[T]`.
- `func (d *DB) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error]` — lazily executes a query and yields mapped rows.
- `func (d *DB) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error]` — lazily executes a query with an explicit `RowMapper[T]`.
- `func (d *DB) InsertBatch(ctx context.Context, table string, columns []string, rows [][]any) (int64, error)` — inserts `rows` via multi-row `INSERT`s, chunked by dialect parameter limits (999 for SQLite, 65535 for PostgreSQL/MySQL), each chunk in its own transaction. Validates `table` and `columns` against strict identifier patterns.
- `func (d *DB) Tx(ctx context.Context, fn func(*Tx) error) error` — runs `fn` in a transaction (commits on `nil`, rolls back on error or panic).

## `Tx`

`type Tx struct { ... }` — transaction with nested savepoint support.

- `func (t *Tx) Depth() int` — returns nesting depth (`0` for root transaction).
- `func (t *Tx) Nested(ctx context.Context, fn func(*Tx) error) error` — runs `fn` inside a `SAVEPOINT` (up to depth 32); rolls back and releases the savepoint on error or panic.
- `func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)` — executes a statement in the transaction.
- `func (t *Tx) Query[T any](ctx context.Context, query string, args ...any) ([]T, error)` — executes a query in the transaction.
- `func (t *Tx) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error)` — executes a query with an explicit `RowMapper[T]` in the transaction.
- `func (t *Tx) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error)` — returns the first row or `db.ErrNoRows`.
- `func (t *Tx) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error)` — `QueryOne` with an explicit `RowMapper[T]`.
- `func (t *Tx) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error]` — lazily executes a query in the transaction.
- `func (t *Tx) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error]` — lazily executes a query with an explicit `RowMapper[T]` in the transaction.

## `Manager`

`type Manager struct { ... }` — opens and manages multiple named `*DB` connections.

- `func NewManager(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*Manager, error)` — opens all connections from `Section`.
- `func (m *Manager) DB(name string) (*DB, error)` — returns a connection by name.
- `func (m *Manager) Default() (*DB, error)` — returns the `"default"` connection.
- `func (m *Manager) Names() []string` — returns sorted connection names.
- `func (m *Manager) Health(ctx context.Context) error` — checks health of all connections.
- `func (m *Manager) Close() error` — closes all connections idempotently.
- `func (m *Manager) Shutdown(ctx context.Context) error` — closes all connections on DI container shutdown.

## Row Mapping and Named Parameters

- `type Named map[string]any` — named query parameters (`:name` rewritten to dialect placeholders).
- `type Row interface { Columns() ([]string, error); Scan(dest ...any) error }` — row abstraction implemented by `*sql.Rows`.
- `type RowMapper[T any] interface { Map(ctx context.Context, row Row) (T, error) }` — maps a `Row` to `T`.
- `type MapperFunc[T any] func(ctx context.Context, row Row) (T, error)` — function adapter implementing `RowMapper[T]` via `Map(ctx context.Context, row Row) (T, error)`.
- `func RegisterMapper[T any](m RowMapper[T])` — registers a custom mapper for `T`.
- `func MapperRegistered[T any]() bool` — reports whether a custom mapper is registered for `T`.

## Observation

- `type Event struct` — query execution event:
  - `DB string` — connection name.
  - `Op string` — `"query"` or `"exec"`.
  - `Query string` — normalized SQL (literals replaced with `?`, truncated to 256 chars).
  - `Duration time.Duration` — execution duration.
  - `Err error` — execution error, if any.
- `type Observer interface { Observe(ctx context.Context, ev Event) }` — receives query events.
- `type ObserverFunc func(ctx context.Context, ev Event)` — function adapter implementing `Observer` via `Observe(ctx context.Context, ev Event)`.
- `func RegisterObserver(o Observer)` — registers a global observer for subsequent connections.
