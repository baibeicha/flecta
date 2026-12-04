# Package `di`

`import "github.com/baibeicha/flecta/di"`

Dependency injection container implementing component graph validation, topological sorting, lifecycle management (`Init`/`Shutdown`), decorators, and request/tenant scopes.

## Errors

- `ErrNotFound` — Component not found and no unambiguous implementor exists.
- `ErrAmbiguous` — Multiple implementors found and none is marked `Primary`.
- `ErrCycle` — Dependency cycle detected.
- `ErrPrivate` — Component exists but is private to another package.
- `ErrDuplicate` — Key registered more than once without `Override`.
- `ErrInvalid` — Invalid provider or decorator definition.
- `ErrBuild` — Component construction or `Init` failed.
- `ErrNotBuilt` — Container has not been built yet.
- `ErrScopedLookup` — Scoped component requested from the root container instead of a `Scope`.
- `ErrScopeViolation` — Singleton component depends on a scoped component.
- `ErrScopeClosed` — Scope has already been closed.

## Interfaces

### `ResolveOption`
```go
type ResolveOption interface{ isResolveOption() }
```
Option for `Resolve` and `ResolveInto` (name, group, optional).

### `Resolver`
```go
type Resolver interface {
	ResolveInto(dst any, opts ...ResolveOption) error
	Validate() error
}
```
Non-generic resolution interface (implemented by `*Container`).

## Types

### `Key`
```go
type Key struct {
	Type  reflect.Type
	Name  string
	Group string
}
```
Composite key of a graph node.
- `func (k Key) String() string` — Formats the key as `Type#Name[Group]`.

### `Site`
```go
type Site struct {
	File string
	Line int
	Func string
}
```
Source location where a component was registered.
- `func (s Site) String() string` — Formats as `File:Line` or `<unknown>`.

### `Diagnostic`
```go
type Diagnostic struct {
	Kind  error
	Chain []Key
	Sites []Site
	Hint  string
	Err   error
}
```
Structured graph error containing error kind, dependency chain, registration sites, and a hint.
- `func (d *Diagnostic) Error() string`
- `func (d *Diagnostic) Unwrap() []error`

### `In` and `Out`
```go
type In struct{}
type Out struct{}
```
Marker structs embedded in parameter (`In`) or result (`Out`) structs of constructors. `In` fields support `name`, `group`, and `optional:"true"` tags. `Out` fields support `name` and `group` tags.

### `Provider`
```go
type Provider struct {
	Ctor     any
	Value    any
	Type     reflect.Type
	Name     string
	Group    string
	As       []reflect.Type
	Private  bool
	Primary  bool
	Scoped   bool
	Override bool
	Site     Site
	Pkg      string
}
```
Definition of a single component (`Ctor`, `Value`, and `Type` are mutually exclusive).

### `Decorator`
```go
type Decorator struct {
	Fn      any
	Name    string
	Group   string
	Private bool
	Site    Site
	Pkg     string
}
```
Definition of a component decorator (`Fn` must be `func(T) T` or `func(T) (T, error)`).

### `ValueResolver`
```go
type ValueResolver func(expr string, typ reflect.Type) (reflect.Value, error)
```
Callback for resolving `value` struct tags into typed values.

### `Container`
```go
type Container struct { /* unexported fields */ }
```
Component graph container.

#### Methods
- `func (c *Container) UseValues(fn ValueResolver)` — Registers a resolver for `value` tags.
- `func (c *Container) Provide(p Provider) error` — Registers a component provider.
- `func (c *Container) Decorate(d Decorator) error` — Registers a component decorator.
- `func (c *Container) Has(k Key) bool` — Reports whether a key is registered.
- `func (c *Container) Validate() error` — Validates the graph (decorators, cycles, missing/ambiguous dependencies) without building.
- `func (c *Container) Build(ctx context.Context) error` — Validates the graph and builds all non-scoped components in topological order.
- `func (c *Container) Start(ctx context.Context) error` — Calls `Init(context.Context) error` on built components that implement it.
- `func (c *Container) Close(ctx context.Context) error` — Calls `Shutdown(context.Context) error` in reverse build order.
- `func (c *Container) NewScope(ctx context.Context) *Scope` — Creates a child `Scope` for per-request/tenant components.
- `func (c *Container) Resolve[T any]() (T, error)` — Resolves a component of type `T`.
- `func (c *Container) ResolveAll[T any]() ([]T, error)` — Resolves all components assignable to `T`.
- `func (c *Container) ResolveInto(dst any, opts ...ResolveOption) error` — Resolves a component into the pointer `dst`.
- `func (c *Container) All() []any` — Returns all built component instances.
- `func (c *Container) Graph() string` — Returns a text representation of the dependency graph.

### `Scope`
```go
type Scope struct { /* unexported fields */ }
```
Child container with its own cache of `Scoped` components.

#### Methods
- `func (s *Scope) Resolve[T any]() (T, error)` — Resolves a component from the scope cache or parent container.
- `func (s *Scope) ResolveInto(dst any, opts ...ResolveOption) error` — Resolves a component into `dst`.
- `func (s *Scope) Close(ctx context.Context) error` — Calls `Shutdown` on scoped components in reverse build order.

## Functions

- `func New() *Container` — Creates an empty `Container`.
- `func WithName(name string) ResolveOption` — Resolves a component by name.
- `func WithGroup(group string) ResolveOption` — Resolves a component by group.
- `func Optional() ResolveOption` — Allows a missing component without returning `ErrNotFound`.
- `func Resolve[T any](r Resolver, opts ...ResolveOption) (T, error)` — Typed helper over `Resolver.ResolveInto`.
