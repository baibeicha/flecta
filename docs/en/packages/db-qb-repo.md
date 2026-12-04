# Package `repo`

`import "github.com/baibeicha/flecta/db/qb/repo"`

Package `repo` provides a thin, type-safe table repository on top of `flecta/db` and `db/qb`. It computes struct metadata once in `New` from `db` struct tags (falling back to lowercased field names; embedded structs are not supported), builds SQL via `db/qb`, executes it via `*db.DB`, and maps rows with `db`'s automatic mapper.

## Constants

- `const DefaultLimit = 20` — default page size used when `PageOpts.Limit <= 0`.

## Options

### `Option`

```go
type Option func(*config)
```

Configures a `Repo[T]` in `New`.

- `func WithPK(column string) Option` — sets the primary key column (default is `"id"` or the field tagged `db:"...,pk"`).
- `func WithColumns(cols ...string) Option` — restricts the repository's column set (PK must be included; validated as SQL identifiers).

### `QueryOption`

Configures `All`.

- `func Where(preds ...qb.Predicate) QueryOption` — adds `WHERE` predicates.
- `func OrderBy(column string, desc bool) QueryOption` — adds `ORDER BY column` (`desc: true` for descending).
- `func Limit(n int) QueryOption` — sets `LIMIT`.
- `func Offset(n int) QueryOption` — sets `OFFSET` (requires `Limit`).

## `Repo[T]`

`type Repo[T any] struct { ... }` — repository for a single table mapped to struct `T`.

- `func New[T any](d *db.DB, table string, opts ...Option) *Repo[T]` — creates a repository for `table`. Configuration errors are stored and returned by `Err()` and all methods.
- `func (r *Repo[T]) Err() error` — returns any configuration error from `New`.
- `func (r *Repo[T]) ByID(ctx context.Context, id any) (T, error)` — fetches a single row by primary key (returns `db.ErrNoRows` if not found).
- `func (r *Repo[T]) All(ctx context.Context, opts ...QueryOption) ([]T, error)` — fetches rows matching `opts`.
- `func (r *Repo[T]) Insert(ctx context.Context, v *T) error` — inserts `*v` (excluding PK) and populates the PK field on `v` if the dialect supports `RETURNING` or `LastInsertId`.
- `func (r *Repo[T]) Update(ctx context.Context, v *T) error` — updates the row matching `v`'s PK with all non-PK columns.
- `func (r *Repo[T]) Delete(ctx context.Context, id any) (int64, error)` — deletes the row with primary key `id` and returns `RowsAffected`.
- `func (r *Repo[T]) Page(ctx context.Context, opts PageOpts) (Page[T], error)` — returns a paginated slice of `T`.

## Pagination Types

### `PageOpts`

Parameters for `Repo[T].Page`. Supports keyset pagination (`After != nil` or `Offset <= 0`) and offset pagination (`Offset > 0`).

| Field | Type | Description |
| :--- | :--- | :--- |
| `Limit` | `int` | Page size (`<= 0` uses `DefaultLimit`). |
| `After` | `any` | Keyset cursor (value of `Order` column). |
| `Offset` | `int` | Offset for offset-based pagination (`> 0` enables offset mode). |
| `Order` | `string` | Sort column (defaults to PK). |
| `Desc` | `bool` | Sort descending. |

### `Page[T]`

Result of `Repo[T].Page`.

| Field | Type | Description |
| :--- | :--- | :--- |
| `Items` | `[]T` | Items on the current page. |
| `Next` | `any` | Next page cursor (last item's PK in keyset mode, `Offset+Limit` in offset mode; `nil` when `HasMore == false`). |
| `HasMore` | `bool` | Whether more items exist beyond this page. |
| `Offset` | `int` | Offset used in offset mode. |
| `Limit` | `int` | Effective page limit. |
