# Package `web/ratelimit`

Import path: `github.com/baibeicha/flecta/web/ratelimit`

In-memory token-bucket rate-limiting middleware for `flecta/web`.

## Configuration

### `Section`

Configuration section bound to `flecta.ratelimit`.

```go
type Section struct {
    RPS       float64  `json:"rps" default:"10"`
    Burst     int      `json:"burst" default:"20"`
    KeyBy     string   `json:"key_by" default:"ip" validate:"oneof=ip subject"`
    SkipPaths []string `json:"skip_paths"`
}
```

- `RPS`: Refill rate in requests per second (default `10`). Must be positive and finite.
- `Burst`: Maximum bucket capacity (default `20`). Must be positive.
- `KeyBy`: Bucket key strategy: `"ip"` (client IP via `web.ClientIP`) or `"subject"` (authenticated principal subject, falling back to IP).
- `SkipPaths`: Exact request URL paths excluded from rate limiting.

## Types & Functions

### `Limiter`

Thread-safe token-bucket rate limiter with lazy refill and periodic cleanup (no background goroutines).

#### `New(cfg *Section) (*Limiter, error)`

Creates a `*Limiter` using `time.Now` as the clock. Zero `RPS`, `Burst`, and `KeyBy` values are replaced with defaults (`10`, `20`, `"ip"`).

#### `NewWithClock(cfg *Section, now func() time.Time) (*Limiter, error)`

Creates a `*Limiter` with a custom clock function (defaults to `time.Now` if `nil`).

#### `(l *Limiter) MiddlewarePriority() int`

Returns `20` (runs after CORS).

#### `(l *Limiter) MiddlewareAfterAuth() bool`

Returns `true` when `l != nil && l.keyBy == "subject"` so `web` places the limiter after `MWAuth`.

#### `(l *Limiter) Middleware() web.Middleware`

Returns the rate-limiting `web.Middleware`. When a request exceeds the limit, sets `Retry-After` (in whole seconds, minimum `1`) and responds with `429 Too Many Requests` (`"rate limit exceeded"`).

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.ratelimit` and `New`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
