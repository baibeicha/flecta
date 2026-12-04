# Package `flags`

`import "github.com/baibeicha/flecta/flags"`

Application feature flags and environment settings resolved from an ordered list of providers. Providers override each other in declaration order (last wins), with in-memory `Set` overrides taking highest precedence. Keys are normalized by trimming whitespace and lowercasing.

## Interfaces

### `Provider`
```go
type Provider interface {
	Bool(ctx context.Context, key string, def bool) bool
	String(ctx context.Context, key string, def string) string
	Int(ctx context.Context, key string, def int) int
	All(ctx context.Context) map[string]any
}
```
Source of flag values. Typed methods return `def` if the key is missing or cannot be converted to the requested type.

## Types

### `Flags`
```go
type Flags struct { /* unexported fields */ }
```
Thread-safe flag registry combining ordered `Provider`s, in-memory overrides, and change subscribers. Implements `Provider`.

#### Methods
- `func (f *Flags) Bool(ctx context.Context, key string, def bool) bool` — Returns the flag value as `bool`, or `def` if missing/unconvertible.
- `func (f *Flags) String(ctx context.Context, key string, def string) string` — Returns the flag value as `string`, or `def` if missing/unconvertible.
- `func (f *Flags) Int(ctx context.Context, key string, def int) int` — Returns the flag value as `int`, or `def` if missing/unconvertible.
- `func (f *Flags) Set(key string, value any)` — Sets an in-memory override (or removes it if `value == nil`) and synchronously notifies subscribers.
- `func (f *Flags) All(ctx context.Context) map[string]any` — Returns a merged copy of all providers and overrides with normalized keys.
- `func (f *Flags) Subscribe(fn func(key string, value any))` — Registers a callback invoked on `Set` calls.

### `Section`
```go
type Section struct {
	Values map[string]any `json:"values"`
}
```
Configuration section bound under `flecta.flags`.

## Functions

- `func New(providers ...Provider) *Flags` — Creates a `Flags` instance; later providers override earlier ones (`nil` providers are ignored).
- `func NewConfig(m map[string]any) Provider` — Creates a snapshot `Provider` from a `map[string]any` with normalized keys.
- `func NewEnv(prefix string) Provider` — Creates an environment-variable `Provider`. Empty `prefix` defaults to `FLECTA_FLAG_`; custom prefixes are uppercased with a trailing `_` if needed.
- `func Module() flecta.Component` — Returns a stateless `flecta` bundle providing the `flecta.flags` config `Section` and `*Flags`.
- `func Enable()` — Idempotently registers `Module()` in the global `flecta` registry via `UseOnce`.
