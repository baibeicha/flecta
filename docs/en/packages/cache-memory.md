# cache/memory

Package `memory` (`github.com/baibeicha/flecta/cache/memory`) is a concurrency-safe in-memory LRU driver for `flecta/cache`. Expired entries are evicted lazily on read; no background goroutines are spawned.

## Functions

- `func Enable()` — registers the `flecta.cache.memory` config section and `*Cache` component in `flecta` (idempotent).
- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundle for `cache/memory`.

## Types

### Cache

- `type Cache struct` — in-memory LRU implementation of `cache.Cache`. Zero value is usable with defaults.
- `func New(cfg *Section) *Cache` — creates a `Cache` from `cfg` (defaults: `10000` entries, `5m` TTL).
- `func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error)` — reads a cloned byte slice for `key`, promoting it in the LRU or evicting it if expired.
- `func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error` — stores a copy of `val` with `ttl` (non-positive uses `DefaultTTL`), evicting the least-recently-used entry if full.
- `func (c *Cache) Delete(ctx context.Context, key string) error` — removes `key`.
- `func (c *Cache) Version(_ context.Context, tag string) (uint64, error)` — returns the current version of `tag` (`0` if never bumped).
- `func (c *Cache) Bump(ctx context.Context, tags ...string) error` — increments tag versions.
- `func (c *Cache) Len() int` — returns the number of stored entries (including unexpired/uncollected).

### Section

```go
type Section struct {
	MaxEntries int           `json:"max_entries" default:"10000"`
	DefaultTTL time.Duration `json:"default_ttl" default:"5m"`
}
```
