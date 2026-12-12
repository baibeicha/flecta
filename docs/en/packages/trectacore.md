# Package `trectacore`

`import "github.com/baibeicha/flecta/trectacore"`

Integrates `github.com/baibeicha/trectacore` into a `flecta` application container. Binds the optional `"trecta"` configuration section, exposes `*Service` and `*trectacore.Engine` in DI, forwards engine egress events to `events.Bus`, registers a `"trectacore"` readiness check in `health.Registry`, and shuts down the engine cleanly on app stop.

## Types

### `Option`
```go
type Option func(*options)
```
Configures the `trectacore` module and `Service`.

### `ServiceDeps`
```go
type ServiceDeps struct {
	di.In

	Config *tc.Config       `optional:"true"`
	Bus    *events.Bus      `optional:"true"`
	Health *health.Registry `optional:"true"`
	Logger *slog.Logger     `optional:"true"`
}
```
DI dependencies consumed by `NewService`.

### `Service`
```go
type Service struct { /* unexported fields */ }
```
Manages a `trectacore.Engine` within a `flecta` application lifecycle.

#### Methods
- `func (s *Service) Init(ctx context.Context) error` — Starts background event forwarding to `events.Bus`, registers the `"trectacore"` health check in `health.Registry`, and starts configured inbound listeners.
- `func (s *Service) Shutdown(ctx context.Context) error` — Stops event forwarding and shuts down the underlying `Engine`. Idempotent.
- `func (s *Service) HealthCheck(ctx context.Context) error` — Reports whether the `Engine` is active and not shut down.
- `func (s *Service) Engine() *tc.Engine` — Returns the underlying `*trectacore.Engine`.
- `func (s *Service) RoundTripper(opts ...tc.ClientOption) http.RoundTripper` — Returns an `http.RoundTripper` enforced by the `Engine`'s policies.
- `func (s *Service) HTTPClient(opts ...tc.ClientOption) *http.Client` — Returns an `*http.Client` backed by `RoundTripper` with `DialTimeout` (defaulting to 30s if non-positive).
- `func (s *Service) DialContext(ctx context.Context, network, addr string) (net.Conn, error)` — Opens an outbound connection through the `Engine`'s routing and SSRF policies.
- `func (s *Service) Reload(cfg *tc.Config) error` — Validates `cfg` and atomically swaps the `Engine`'s runtime configuration.

## Functions

- `func DefaultConfig() *tc.Config` — Returns `trectacore`'s baseline production-safe configuration.
- `func Module(opts ...Option) flecta.Component` — Returns a stateless `flecta` component bundle that binds the `"trecta"` config section and provides `*Service` and `*trectacore.Engine`.
- `func Enable(opts ...Option)` — Registers the `trectacore` module in the global `flecta` registry once (via `UseOnce`).
- `func NewService(deps ServiceDeps) (*Service, error)` — Constructs a `Service` with default options.
- `func NewServiceWithOptions(deps ServiceDeps, opts ...Option) (*Service, error)` — Constructs a `Service` configured with `opts`.
- `func WithConfig(cfg *tc.Config) Option` — Overrides the DI-bound `"trecta"` config section with `cfg`.
- `func WithTransportRegistry(reg *transport.Registry) Option` — Sets an explicit `transport.Registry` for the `Engine`.
- `func WithRegistryHook(fn func(*transport.Registry)) Option` — Registers a callback invoked on `transport.Registry` (defaulting to `presets.DefaultRegistry()`) before `Engine` construction.
- `func WithInboundRegistry(reg *inbound.Registry) Option` — Sets an explicit `inbound.Registry` for the `Engine`.
- `func WithInboundRegistryHook(fn func(*inbound.Registry)) Option` — Registers a callback invoked on `inbound.Registry` (defaulting to `presets.DefaultInboundRegistry()`) before `Engine` construction.
- `func WithEngineOptions(opts ...tc.Option) Option` — Appends low-level `trectacore.Option` values passed to `trectacore.New`.
- `func WithClientOptions(opts ...tc.ClientOption) Option` — Appends default `trectacore.ClientOption` values used by `RoundTripper` and `HTTPClient`.
- `func WithDialOptions(opts ...tc.DialOption) Option` — Appends default `trectacore.DialOption` values used by `DialContext`.
