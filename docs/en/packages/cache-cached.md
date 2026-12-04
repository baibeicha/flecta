# cache/cached

Package `cached` (`github.com/baibeicha/flecta/cache/cached`) provides a caching repository decorator and a cached SQL query helper on top of `flecta/cache` and `flecta/db`.

Invalidation is version-based: writes call `cache.Bump` on the table/tags so stale keys become unreadable without per-key deletion. Cache operations are best-effort and fail-open on cache errors.

## Variables

- `ErrNilRepo = errors.New("cached: nil repository")` — returned by `Repository` methods when constructed with a `nil` repository.
- `ErrNilDB = errors.New("cached: nil db")` — returned by `Query` when `db` is `nil`.

## Functions

- `func Query[T any](ctx context.Context, c cache.Cache, d *db.DB, tags []string, ttl time.Duration, query string, args ...any) ([]T, error)` — executes `d.Query[T]` and caches the result under `VersionedKey(tags, HashKey(...))`. Empty results are cached as non-nil `[]T{}`. If `c == nil`, executes directly without caching.

## Types

### Repo

```go
type Repo[T any] interface {
	ByID(ctx context.Context, id any) (T, error)
	Insert(ctx context.Context, v *T) error
	Update(ctx context.Context, v *T) error
	Delete(ctx context.Context, id any) (int64, error)
}
```

### Repository

- `type Repository[T any] struct` — caching decorator for a single-table repository.
- `func New[T any](repo Repo[T], c cache.Cache, table string, ttl time.Duration) *Repository[T]` — wraps `repo` with `c` using `table` as the version tag. `ttl <= 0` defaults to `cache.DefaultTTL`; `c == nil` acts as a transparent passthrough.
- `func (r *Repository[T]) ByID(ctx context.Context, id any) (T, error)` — returns a record by primary key, caching hits (errors are not cached).
- `func (r *Repository[T]) Insert(ctx context.Context, v *T) error` — inserts `v` and bumps `table` (best-effort).
- `func (r *Repository[T]) Update(ctx context.Context, v *T) error` — updates `v` and bumps `table` (best-effort).
- `func (r *Repository[T]) Delete(ctx context.Context, id any) (int64, error)` — deletes by primary key and bumps `table` (best-effort).
