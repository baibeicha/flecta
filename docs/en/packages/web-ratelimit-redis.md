# Package `web/ratelimit/redis`

Import path: `github.com/baibeicha/flecta/web/ratelimit/redis`

Distributed Redis-backed token-bucket rate limiter for `flecta/web`.

## Constants

- `DefaultAddr = "localhost:6379"`
- `DefaultPrefix = "flecta:rl:"`
- `DefaultRPS = 10.0`
- `DefaultBurst = 20`
- `DefaultKeyBy = "ip"`

## Configuration

### `Section`

Configuration section bound to `flecta.ratelimit.redis`.

```go
type Section struct {
    Addr       string        `json:"addr" default:"localhost:6379"`
    Username   string        `json:"username"`
    Password   config.Secret `json:"password"`
    DB         int           `json:"db" default:"0"`
    Prefix     string        `json:"prefix" default:"flecta:rl:"`
    RPS        float64       `json:"rps" default:"10"`
    Burst      int           `json:"burst" default:"20"`
    KeyBy      string        `json:"key_by" default:"ip"`
    SkipPaths  []string      `json:"skip_paths"`
    FailClosed bool          `json:"fail_closed" default:"false"`
    TLS        *TLSSection   `json:"tls"`
}
```

- `Addr`, `Username`, `Password`, `DB`: Redis connection settings.
- `Prefix`: Key prefix for Redis hashes (default `"flecta:rl:"`).
- `RPS`, `Burst`: Token bucket rate and capacity.
- `KeyBy`: `"ip"` or `"subject"`. When `"subject"`, the subject is extracted via `Subject() string` (or the `Subject` field) on `web.Principal`, falling back to IP if unavailable.
- `SkipPaths`: Exact `URL.Path` values excluded from rate limiting.
- `FailClosed`: When `true`, Redis errors return `503 Service Unavailable`; when `false` (default), requests pass through (fail-open).
- `TLS`: Optional TLS configuration (`nil` allows plaintext only on loopback addresses unless `AllowInsecure` is set).

### `TLSSection`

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

- `CAFile`: PEM file of trusted root CAs (replaces system roots).
- `CertFile`, `KeyFile`: Client certificate and key pair for mTLS.
- `ServerName`: Expected server name for certificate verification.
- `InsecureSkipVerify`: Skips server certificate verification (development only).
- `AllowInsecure`: Allows plaintext Redis connections to non-loopback addresses when TLS is not configured.

## Types & Functions

### `Limiter`

Immutable, concurrency-safe distributed token-bucket limiter using an atomic Redis Lua script (`EVALSHA` with `EVAL` fallback).

#### `New(client redis.UniversalClient, cfg *Section) (*Limiter, error)`

Creates a `*Limiter` using `time.Now` as the clock.

#### `NewWithClock(client redis.UniversalClient, cfg *Section, now func() time.Time) (*Limiter, error)`

Creates a `*Limiter` with a custom clock function.

#### `(l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error)`

Consumes one token for `key`. Returns `(allowed, retryAfter, err)`.

#### `(l *Limiter) MiddlewarePriority() int`

Returns `20`.

#### `(l *Limiter) MiddlewareAfterAuth() bool`

Returns `true` when `l != nil && l.keyBy == "subject"`, instructing the `web` server to place the middleware after `MWAuth` so the authenticated principal is available in context.

#### `(l *Limiter) Middleware() web.Middleware`

Returns `web.Middleware`. Responds with `429 Too Many Requests` and `Retry-After` (in whole seconds, minimum `1`) when rate-limited.

#### `(l *Limiter) Close() error`

Closes the owned Redis client (if created by `Module`/`Enable`).

#### `(l *Limiter) Shutdown(ctx context.Context) error`

Calls `l.Close()`.

### `Connect(ctx context.Context, cfg *Section) (*redis.Client, error)`

Connects to Redis using `cfg` (including TLS validation) and pings with a 2-second timeout.

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.ratelimit.redis` and `*Limiter`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
