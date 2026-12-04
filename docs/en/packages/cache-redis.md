# cache/redis

Package `redis` (`github.com/baibeicha/flecta/cache/redis`) is the Redis driver for `flecta/cache` built on `go-redis`. It supports key prefixing, tag version pub/sub invalidation (`Watch`), and distributed locking (`Locker`).

## Constants

- `DefaultAddr = "localhost:6379"` — default Redis address.
- `DefaultPrefix = "flecta:cache:"` — default key prefix.
- `DefaultTTL = cache.DefaultTTL` — default entry TTL.
- `DefaultLockTTL = 10 * time.Second` — default lock lease TTL when `Acquire` receives a non-positive TTL.
- `DefaultLockPrefix = DefaultPrefix + "lock:"` — default distributed lock key prefix.

## Functions

- `func Connect(ctx context.Context, cfg *Section) (*redis.Client, error)` — creates a `go-redis` client and verifies connectivity with a 2s `Ping`.
- `func Enable()` — registers the `flecta.cache.redis` config section and `*Cache` component in `flecta` (idempotent).
- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundle for `cache/redis`.

## Types

### Cache

- `type Cache struct` — Redis implementation of `cache.Cache`.
- `func New(client Client, opts ...Option) *Cache` — creates a `Cache` over `client`.
- `func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error)` — reads a value by `Prefix+key`.
- `func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error` — stores a value with `ttl` (uses `DefaultTTL` if non-positive).
- `func (c *Cache) Delete(ctx context.Context, key string) error` — deletes `Prefix+key`.
- `func (c *Cache) Version(ctx context.Context, tag string) (uint64, error)` — reads the current version of `tag`.
- `func (c *Cache) Bump(ctx context.Context, tags ...string) error` — increments tag versions and publishes them to `<Prefix>invalidate` (best-effort).
- `func (c *Cache) Watch(ctx context.Context, onInvalidate func(tag string)) error` — subscribes to `<Prefix>invalidate` and invokes `onInvalidate` for each invalidated tag.

### Locker

- `type Locker struct` — Redis implementation of `cache.Locker` using atomic `SET NX PX` and Lua release scripts.
- `func NewLocker(client Client) *Locker` — creates a `Locker` over `client`.
- `func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (func(), bool, error)` — attempts to acquire `key` for `ttl`, returning a token-checked `release` function.

### Option

- `type Option func(*Cache)` — configures `Cache`.
- `func WithPrefix(prefix string) Option` — sets the key prefix (defaults to `DefaultPrefix`).
- `func WithTTL(ttl time.Duration) Option` — sets the default entry TTL (non-positive means no expiration).

### Section

```go
type Section struct {
	Addr     string        `json:"addr" default:"localhost:6379"`
	Username string        `json:"username"`
	Password config.Secret `json:"password"`
	DB       int           `json:"db" default:"0"`
	Prefix   string        `json:"prefix" default:"flecta:cache:"`
	TTL      time.Duration `json:"ttl" default:"5m"`
	TLS      *TLSSection   `json:"tls"`
}
```

### TLSSection

```go
type TLSSection struct {
	CAFile             string `json:"ca_file"`
	CertFile           string `json:"cert_file"`
	KeyFile            string `json:"key_file"`
	ServerName         string `json:"server_name"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	AllowInsecure      bool   `json:"allow_insecure"`
}
```
