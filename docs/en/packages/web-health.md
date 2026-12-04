# Package `web/health`

Import path: `github.com/baibeicha/flecta/web/health`

Liveness and readiness endpoints for `flecta/web`.

## Types & Functions

### `Check`

```go
type Check func(ctx context.Context) error
```

A named health check function.

### `CheckResult`

```go
type CheckResult struct {
    Name string
    Err  error
}
```

Result of executing a single named health check.

### `Registry`

Thread-safe registry of named `Check` functions.

#### `NewRegistry() *Registry`

Creates an empty `*Registry`.

#### `(r *Registry) Add(name string, c Check)`

Registers a check under `name`. Ignores `nil` checks.

#### `(r *Registry) Results(ctx context.Context) []CheckResult`

Executes all registered checks and returns their results sorted by check name. Returns `nil` if `r == nil`.

#### `(r *Registry) Check(ctx context.Context) error`

Executes all registered checks and returns a joined error (`errors.Join`) of all failures, or `nil` if all pass.

### `Section`

Configuration section bound to `flecta.health`.

```go
type Section struct {
    LivePath  string `json:"live_path" default:"/healthz"`
    ReadyPath string `json:"ready_path" default:"/readyz"`
}
```

### `Controller`

Registers liveness and readiness HTTP routes.

#### `NewController(reg *Registry, cfg *Section) *Controller`

Creates a `*Controller`. If `cfg == nil`, defaults `LivePath` to `"/healthz"` and `ReadyPath` to `"/readyz"`.

#### `(c *Controller) Routes(r *web.Router)`

Registers `GET` handlers on `c.cfg.LivePath` and `c.cfg.ReadyPath`:
- Liveness (`LivePath`): returns `200 OK` with `{"status": "ok"}`.
- Readiness (`ReadyPath`): runs `c.reg.check(ctx)`. If all checks pass, returns `200 OK` with `{"status": "ok"}`. If any check fails, logs the detailed errors at `slog.Error` level and returns `503 Service Unavailable` with `{"status": "unhealthy", "failing": [...]}` (omitting error messages to avoid leaking DSNs or credentials).

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.health`, `NewRegistry`, and `NewController`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
