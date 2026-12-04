# Package `web/metrics`

Import path: `github.com/baibeicha/flecta/web/metrics`

Prometheus-format metrics collection and exposition for `flecta`.

## Configuration

### `Section`

Configuration section bound to `flecta.metrics`.

```go
type Section struct {
    Path      string        `json:"path" default:"/metrics"`
    Enabled   bool          `json:"enabled" default:"false"`
    MaxSeries int           `json:"max_series" default:"1000"`
    AllowCIDR []string      `json:"allow_cidr"`
    Token     config.Secret `json:"token"`
}
```

- `Path`: Exposition path (must start with `"/"`, default `"/metrics"`).
- `Enabled`: Enables the `/metrics` route (default `false`).
- `MaxSeries`: Maximum unique series per metric (default `1000`). Excess HTTP metric series collapse `route` to `"other"`.
- `AllowCIDR`: IP CIDRs allowed to access `/metrics`. Empty means no IP restriction.
- `Token`: Static secret token checked via `X-Metrics-Token` or `Authorization: Bearer`.

## Errors

- `ErrNilRegistry`: Returned by `New` when `reg` is `nil`.
- `ErrInvalidPath`: Returned by `New` when `Section.Path` does not start with `"/"`.

## Types & Functions

### `Sample`

```go
type Sample struct {
    Name   string
    Type   string
    Labels map[string]string
    Value  float64
}
```

Snapshot of a single metric series (`Type` is `"counter"`, `"gauge"`, or `"histogram"`, where `Value` for histograms is the observation count).

### `Registry`

In-memory thread-safe metric registry storing counters, gauges, and histograms.

#### `NewRegistry() *Registry`

Creates an empty `*Registry` with `maxSeries = 1000`.

#### `(r *Registry) SetMaxSeries(n int)`

Sets the maximum unique series per metric (`n <= 0` resets to `1000`).

#### `(r *Registry) Inc(name, help string, labels map[string]string)`

Increments a counter by `1`. Invalid metric/label names or reserved labels (`__*`, `le`) are ignored.

#### `(r *Registry) Set(name, help string, labels map[string]string, value float64)`

Sets a gauge to `value`.

#### `(r *Registry) Observe(name, help string, labels map[string]string, d time.Duration)`

Records a duration observation (in seconds) into a histogram with buckets `0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, +Inf`.

#### `(r *Registry) Snapshot() []Sample`

Returns a sorted copy of all series values plus `go_goroutines` and `go_memstats_alloc_bytes` runtime metrics. Returns `nil` if `r == nil`.

#### `(r *Registry) Handler() http.Handler`

Returns an `http.Handler` serving Prometheus text exposition format `0.0.4` (`text/plain; version=0.0.4; charset=utf-8`).

#### `(r *Registry) Middleware() web.Middleware`

Returns HTTP middleware recording `flecta_http_requests_total{method,route,status}` and `flecta_http_request_duration_seconds{method,route,status}`. Uses `web.RoutePattern(ctx)` for `route` (or `"unmatched"` when unavailable).

### `Endpoint`

Exposes the metrics HTTP route with optional CIDR and token guards.

#### `New(reg *Registry, cfg *Section) (*Endpoint, error)`

Creates an `*Endpoint`, applies defaults, validates `Path` and `AllowCIDR`, and applies `MaxSeries` to `reg`.

#### `(e *Endpoint) Routes(r *web.Router)`

Registers `GET cfg.Path` if `cfg.Enabled` is `true`, wrapped with CIDR/token authorization when configured.

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.metrics`, `NewRegistry`, `New`, and observers for `broker`, `httpc`, `cache`, and `db`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
