# discovery

Package `discovery` (`github.com/baibeicha/flecta/discovery`) provides service discovery primitives: address resolvers, instance load balancers, and a caching manager with periodic background refresh. It depends only on the Go standard library.

## Constants

- `DefaultTTL = 30 * time.Second` — default cache TTL for DNS resolver and `Manager`.
- `DefaultTimeout = 5 * time.Second` — default per-`Resolve` timeout in `Manager`.

## Variables

- `ErrNotFound = errors.New("service not found")` — service not found or has no instances.
- `ErrWatchUnsupported = errors.New("watch is not supported")` — resolver does not support `Watch`.
- `ErrInvalidService = errors.New("invalid service name")` — invalid service name.
- `ErrClosed = errors.New("manager is closed")` — manager is already closed.

## Types

### Instance

```go
type Instance struct {
	Addr     string            // host:port
	Weight   int               // <= 0 treated as 1
	Metadata map[string]string
}
```

### Resolver & Implementations

```go
type Resolver interface {
	Resolve(ctx context.Context, service string) ([]Instance, error)
	Watch(ctx context.Context, service string, fn func([]Instance)) error
}
```

- `func NewStatic(services map[string][]Instance) Resolver` — creates a static resolver from `map[service][]Instance` (copies input map and metadata).
- `func NewDNS(opts DNSOptions) Resolver` — creates an SRV-record resolver with a TTL cache.
- `type DNSOptions struct` — configures `NewDNS`:
  - `LookupSRV func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)`
  - `TTL time.Duration`
- `type ResolverFunc func(ctx context.Context, service string) ([]Instance, error)` — function adapter for `Resolver` (`Watch` returns `ErrWatchUnsupported`).
- `func (f ResolverFunc) Resolve(ctx context.Context, service string) ([]Instance, error)`
- `func (ResolverFunc) Watch(context.Context, string, func([]Instance)) error`

### Picker & Implementations

```go
type Picker interface {
	Pick(instances []Instance) (Instance, bool)
}
```

- `func NewRoundRobin() Picker` — creates a concurrency-safe round-robin picker.
- `type RoundRobin struct`
  - `func (p *RoundRobin) Pick(instances []Instance) (Instance, bool)`
- `func NewWeighted() Picker` — creates a concurrency-safe weighted random picker.
- `type Weighted struct`
  - `func (p *Weighted) Pick(instances []Instance) (Instance, bool)`

### Manager & Option

- `type Manager struct` — caches `Resolver` responses with stale-if-error fallback and periodic background refresh.
- `func NewManager(r Resolver, opts ...Option) *Manager` — creates a `Manager`.
- `func (m *Manager) Get(ctx context.Context, service string) ([]Instance, error)` — returns cached or freshly resolved instances (falls back to stale cached value on error).
- `func (m *Manager) Watch(service string)` — registers `service` for background refresh (idempotent).
- `func (m *Manager) Close() error` — stops background refresh and waits for its goroutine (idempotent).
- `func (m *Manager) Shutdown(context.Context) error` — DI shutdown hook (calls `Close`).
- `type Option func(*Manager)` — configures `Manager`.
- `func WithTTL(d time.Duration) Option` — sets cache TTL (`<= 0` means `DefaultTTL`).
- `func WithTimeout(d time.Duration) Option` — sets per-`Resolve` timeout (`<= 0` disables timeout).
- `func WithRefreshInterval(d time.Duration) Option` — sets background refresh interval (`<= 0` disables background refresh).
- `func WithErrorHandler(fn func(service string, err error)) Option` — sets an error callback for failed background refreshes and `Get` calls.
