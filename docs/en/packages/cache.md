# cache

Package `cache` (`github.com/baibeicha/flecta/cache`) provides caching primitives for `flecta`: TTL storage, `GetOrLoad` with singleflight deduplication, versioned tag invalidation, observer hooks, and distributed stampede protection (`LockedGetOrLoad`).

## Constants

- `DefaultTTL = 5 * time.Minute` — default TTL used when `0` is passed.

## Functions

- `func GetJSON[T any](ctx context.Context, c Cache, key string) (T, bool, error)` — reads and unmarshals a JSON value.
- `func SetJSON[T any](ctx context.Context, c Cache, key string, v T, ttl time.Duration) error` — marshals and stores a JSON value.
- `func GetOrLoad[T any](ctx context.Context, c Cache, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error)` — returns a cached value or loads it using `load`, deduplicating concurrent in-process misses via singleflight (`DoContext`, respecting `ctx` cancellation for waiting callers and safely cleaning up/propagating panics).
- `func ForgetFlight(key string)` — removes `key` from the package-level singleflight group so subsequent `GetOrLoad` calls start a fresh load instead of waiting on an in-flight call.
- `func LockedGetOrLoad[T any](ctx context.Context, c Cache, locker Locker, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error)` — returns a cached value or loads it under a distributed `Locker` with fail-open fallback if the lock is unavailable or `ctx` expires.
- `func Key(namespace string, parts ...string) string` — joins `namespace` and `parts` with `":"`.
- `func HashKey(namespace, query string, args ...any) string` — builds a deterministic key for a query and JSON-serialized arguments.
- `func NamespaceOf(key string) string` — returns the namespace prefix before the first `":"`.
- `func VersionedKey(ctx context.Context, c Cache, tags []string, key string) (string, error)` — embeds current tag versions into `key` (e.g., `"users:v42:by_id:1"`).
- `func RegisterObserver(o Observer)` — registers a global cache observer.
- `func Notify(ctx context.Context, ev Event)` — dispatches a cache event to registered observers.

## Types

### Cache

```go
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Version(ctx context.Context, tag string) (uint64, error)
	Bump(ctx context.Context, tags ...string) error
}
```

### Locker

```go
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (release func(), ok bool, err error)
}
```

### VersionCache

- `type VersionCache struct { Cache }` — wraps `Cache` with a local TTL cache for tag versions (default `1s`).
- `func NewVersionCache(c Cache, ttl time.Duration) Cache` — creates a `VersionCache`.
- `func (v *VersionCache) Version(ctx context.Context, tag string) (uint64, error)` — reads tag version from local cache or backend.
- `func (v *VersionCache) Bump(ctx context.Context, tags ...string) error` — increments tag versions in backend and clears local entries.
- `func (v *VersionCache) Invalidate(tag string)` — drops the locally cached version for `tag` without hitting the backend.

### Event & Observer

```go
type Event struct {
	Op        string // get | set | delete | bump | load
	Namespace string
	Key       string
	Result    string // hit | miss | ok | error
	Duration  time.Duration
	Err       error
}

type Observer interface {
	Observe(ctx context.Context, ev Event)
}

type ObserverFunc func(ctx context.Context, ev Event)
```

- `func (f ObserverFunc) Observe(ctx context.Context, ev Event)` — implements `Observer`.
