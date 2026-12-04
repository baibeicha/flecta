# Package `flecta`

`import "github.com/baibeicha/flecta"`

Modular framework for web applications and microservices. Acts as a facade over `di` (component graph), `config` (sections, placeholders, `Props`), and `events` (in-process event bus).

## Interfaces

### `Component`
```go
type Component interface{ isComponent() }
```
Describes a component in the dependency graph.

### `Option`
```go
type Option interface{ isOption() }
```
Application-level configuration option passed to `Run` or `New` alongside components.

### `Opt`
```go
type Opt interface{ isOpt() }
```
Component-level option passed to component constructors (`Of`, `Auto`, `Value`, `Config`, `Mock`, `Decorate`).

## Types

### `App`
```go
type App struct { /* unexported fields */ }
```
Application instance holding component definitions and the built container graph.

#### Methods
- `func (a *App) Build(ctx context.Context) error` — Executes the `Collect..Init` phases, loads configuration, builds and starts the DI container, and attaches event listeners. Idempotent; subsequent calls return the same error.
- `func (a *App) Close(ctx context.Context) error` — Shuts down container components, drains the event bus, and closes the logger. Idempotent.
- `func (a *App) Container() *di.Container` — Returns the underlying DI container for `Resolve`, `Validate`, or `Graph`.
- `func (a *App) NewScope(ctx context.Context) *di.Scope` — Creates a new scope for per-request/tenant components. Returns `nil` if the container is not built.
- `func (a *App) Props() *config.Props` — Returns the effective configuration properties. Returns `nil` if the loader is not initialized.
- `func (a *App) WriteExample(w io.Writer) error` — Writes a configuration template based on the application's registered config sections.
- `func (a *App) DumpConfig(w io.Writer) error` — Loads and writes the effective configuration with secrets masked.

## Functions

### Component Registration
- `func Of(ctor any, opts ...Opt) Component` — Registers a component using a constructor function.
- `func Auto[T any](opts ...Opt) Component` — Registers a struct component whose fields are populated via `inject`/`value` tags.
- `func Value[T any](v T, opts ...Opt) Component` — Registers a pre-built instance under its exact type `T`.
- `func Config[T any](opts ...Opt) Component` — Registers a configuration section under `flecta.<module>` (derived from `T` unless `Path` is specified).
- `func Mock[T any](v T, opts ...Opt) Component` — Overrides a component with a constructor, instance, or modifier `func(*T)`.
- `func Decorate(fn any, opts ...Opt) Component` — Wraps an already registered component using `func(T) T`.
- `func Module(items ...any) Component` — Bundles components and options into a stateless unit that can be passed to `New`, `Run`, or `Use`.

### Global Registry & Lifecycle
- `func Use(items ...any)` — Appends components or options to the global registry (typically called from `init`).
- `func UseOnce(key any, items ...any)` — Idempotently appends items to the global registry under `key`. Subsequent calls with the same key are ignored until `ResetRegistry` is called.
- `func ResetRegistry()` — Clears the global registry and `UseOnce` keys (intended for testing).
- `func New(items ...any) *App` — Creates an `*App` combining the global registry and explicit items.
- `func Run(items ...any) error` — Builds the application and blocks until `SIGINT` or `SIGTERM`, then closes the application.
- `func WriteExample(w io.Writer) error` — Writes a configuration template for globally registered sections.
- `func DumpConfig(w io.Writer) error` — Writes the effective configuration for globally registered sections with secrets masked.

### Component Options (`Opt`)
- `func As[I any]() Opt` — Restricts the interfaces under which the component is exposed.
- `func Name(name string) Opt` — Sets the component's key identifier.
- `func Primary() Opt` — Marks the implementation as the preferred choice for its interface.
- `func Private() Opt` — Restricts visibility to the registering package.
- `func Group(name string) Opt` — Places the component into a named group.
- `func Path(path string) Opt` — Sets an explicit config section path instead of using the naming convention.
- `func NotListener() Opt` — Disables automatic event bus subscription for components with a `Handle(context.Context, E) error` method.
- `func Scoped() Opt` — Marks the component as per-scope (per-request/tenant).

### Application Options (`Option`)
- `func WithConfig(path string) Option` — Sets the config file path, overriding auto-discovery.
- `func WithProfile(names ...string) Option` — Adds configuration profiles (`config.<profile>.json` layered over the base file).
- `func Set(path string, v any) Option` — Adds a programmatic configuration override as the highest-precedence layer.
- `func Lenient() Option` — Disables strict mode so unknown keys under `flecta` are ignored.
- `func WithEvents(opts ...events.Option) Option` — Configures the event bus.
- `func WithLogger(l *slog.Logger) Option` — Replaces the default logger.
