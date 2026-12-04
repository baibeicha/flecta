# Package `mongo`

`import "github.com/baibeicha/flecta/db/mongo"`

Package `mongo` provides a MongoDB driver for `flecta` with connection management, health checks, and typed `Collection[T]` wrappers. Unlike `db/sqlite`, `db/postgres`, and `db/mysql`, it does not use `database/sql` and has its own `flecta.mongo` config section.

## Constants and Errors

- `const DefaultMaxTime = 30 * time.Second` — default operation timeout for `Find`, `FindOne`, `UpdateByID`, `DeleteByID`, and `Count` when `Section.MaxTime` is zero or negative.
- `var ErrNotFound = errors.New("mongo: not found")` — returned by `FindOne` when no document matches (check with `errors.Is`).
- `var ErrUnsafeFilter = errors.New("mongo: unsafe filter operator")` — returned when a filter/update contains blocked operators (`$where`, `$function`, `$expr`, `$accumulator`, `$map`), invalid `$` keys, or exceeds max nesting depth (64).

## Configuration

### `Section`

Configuration section `flecta.mongo`.

| Field | Type | Tags / Default | Description |
| :--- | :--- | :--- | :--- |
| `URI` | `string` | `json:"uri" validate:"required"` | MongoDB connection URI (`mongodb://` or `mongodb+srv://`). |
| `Database` | `string` | `json:"database" validate:"required"` | Target database name. |
| `Timeout` | `time.Duration` | `json:"timeout" default:"10s"` | Ping timeout on connection (`<= 0` uses `10s`). |
| `MaxTime` | `time.Duration` | `json:"max_time" default:"30s"` | Default operation timeout when context has no deadline (`<= 0` uses `DefaultMaxTime`). |
| `AllowInsecure` | `bool` | `json:"allow_insecure"` | Allows non-loopback connections without TLS (`mongodb://` without `tls=true`). For development only. |

## DI Integration

- `func Module() flecta.Component` — returns a stateless component providing `flecta.mongo` `Section` and `*DB`.
- `func Enable()` — registers `Module()` idempotently until `flecta.ResetRegistry`.

## `DB`

`type DB struct { ... }` — MongoDB client and selected database.

- `func New(ctx context.Context, cfg *Section) (*DB, error)` — connects to MongoDB, validates URI TLS requirements, pings primary, and returns `*DB`.
- `func (d *DB) Client() *mongoDriver.Client` — returns the underlying `mongo-driver` client.
- `func (d *DB) Database() *mongoDriver.Database` — returns the underlying `mongo-driver` database.
- `func (d *DB) Collection[T any](name string) *Collection[T]` — returns a typed `*Collection[T]` for `name`.
- `func (d *DB) Health(ctx context.Context) error` — pings the primary server.
- `func (d *DB) Close(ctx context.Context) error` — disconnects the client idempotently.
- `func (d *DB) Shutdown(ctx context.Context) error` — disconnects the client on DI container shutdown.

## `Collection[T]`

`type Collection[T any] struct { ... }` — typed MongoDB collection. Filters and update documents are sanitized before execution.

### Find Options

- `type FindOption func(*findOptions)` — configures `Find`.
- `func Limit(n int) FindOption` — limits the number of returned documents (`0` removes limit, `< 0` returns a single batch).
- `func Skip(n int) FindOption` — skips the first `n` documents.
- `func Sort(field string, desc bool) FindOption` — adds a sort field (`desc: true` for descending). Multiple calls form a compound sort key.

### Methods

- `func (c *Collection[T]) Insert(ctx context.Context, docs ...*T) error` — inserts one or more documents (empty slice is a no-op; `nil` element returns an error).
- `func (c *Collection[T]) Find(ctx context.Context, filter any, opts ...FindOption) ([]T, error)` — returns matching documents (`nil` filter matches all).
- `func (c *Collection[T]) FindOne(ctx context.Context, filter any) (T, error)` — returns the first matching document or `ErrNotFound`.
- `func (c *Collection[T]) UpdateByID(ctx context.Context, id any, update any) (int64, error)` — updates a document by `_id` and returns `ModifiedCount` (`0` if not found). Rejects `$` keys in `id`.
- `func (c *Collection[T]) DeleteByID(ctx context.Context, id any) (int64, error)` — deletes a document by `_id` and returns `DeletedCount` (`0` if not found). Rejects `$` keys in `id`.
- `func (c *Collection[T]) Count(ctx context.Context, filter any) (int64, error)` — returns the count of matching documents.
