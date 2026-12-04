# events

Package `events` (`github.com/baibeicha/flecta/events`) is a typed, standalone in-process event bus. Subscriptions are keyed by Go type rather than string topics.

## Variables

- `ErrClosed = errors.New("events: bus closed")` — returned when operating on a closed bus.
- `ErrBackpressure = errors.New("events: queue full")` — returned when the async queue is full under `BackpressureError`.
- `ErrPublishCycle = errors.New("events: publish cycle")` — returned when re-entrant publishing exceeds the maximum depth.

## Functions

- `func Emit[E any](ctx context.Context, em Emitter, e E) error` — publishes a typed event through an `Emitter`.
- `func EventID(ctx context.Context) (string, bool)` — extracts the current event ID from `ctx` (populated by `Trace()`).
- `func PublisherFor[E any](b *Bus) Publisher[E]` — adapts `*Bus` to `Publisher[E]`.

## Types

### Bus

- `type Bus struct` — in-process event bus.
- `func New(opts ...Option) *Bus` — creates a new event bus.
- `func (b *Bus) Publish[E any](ctx context.Context, ev E) error` — delivers `ev` to subscribers of type `E`.
- `func (b *Bus) Emit(ctx context.Context, ev any) error` — delivers an event whose type is known only at runtime.
- `func (b *Bus) Subscribe[E any](fn func(ctx context.Context, e E) error, opts ...SubOption) (*Subscription, error)` — subscribes `fn` to events of type `E`.
- `func (b *Bus) SubscribeAny(t reflect.Type, fn func(ctx context.Context, v any) error, opts ...SubOption) (*Subscription, error)` — subscribes a type-erased handler.
- `func (b *Bus) Running() int` — returns the number of active worker goroutines.
- `func (b *Bus) Shutdown(ctx context.Context) error` — closes admission, drains the queue, and stops workers.

### Interfaces

- `type Emitter interface { Emit(ctx context.Context, e any) error }` — non-generic publishing interface implemented by `*Bus`.
- `type Publisher[E any] interface { Publish(ctx context.Context, e E) error }` — typed publisher interface for mocking.

### Event & Middleware

```go
type Event struct {
	Type  reflect.Type
	Value any
	ID    uuid.UUID
	Time  time.Time
}

type Handler func(ctx context.Context, e Event) error
type Middleware func(next Handler) Handler
```

- `func Log(l *slog.Logger) Middleware` — logs event delivery and errors.
- `func Recover() Middleware` — converts handler panics into errors.
- `func Timeout(d time.Duration) Middleware` — limits per-event handling duration.
- `func Trace() Middleware` — injects the event ID into the context.

### Option

- `type Option func(*busConfig)` — configures `Bus`.
- `func WithWorkers(n int) Option` — sets async worker pool size (defaults to `GOMAXPROCS`).
- `func WithQueue(n int) Option` — sets async queue capacity (defaults to `1024`).
- `func OnBackpressure(p Policy) Option` — sets async queue overflow policy.
- `func WithErrorHandler(fn func(ctx context.Context, e Event, err error)) Option` — sets async error handler (defaults to `slog`).
- `func WithLogger(l *slog.Logger) Option` — sets the bus logger.
- `func WithMiddleware(mw ...Middleware) Option` — appends bus middleware.

### Policy & ErrorPolicy

```go
type Policy int
const (
	BackpressureError Policy = iota
	BackpressureDrop
	BackpressureBlock
)

type ErrorPolicy int
const (
	FailFast ErrorPolicy = iota
	JoinErrors
)
```

### SubOption & Subscription

- `type SubOption func(*subConfig)` — configures a subscription.
- `func Async() SubOption` — delivers events via the worker pool using `context.WithoutCancel`.
- `func Join() SubOption` — joins all synchronous handler errors instead of failing fast.
- `func Named(name string) SubOption` — sets a diagnostic name for the subscription.
- `func Priority(n int) SubOption` — sets invocation order (lower values run first).
- `type Subscription struct` — active subscription.
- `func (s *Subscription) Close() error` — cancels the subscription (idempotent).
- `func (s *Subscription) Name() string` — returns the subscription's diagnostic name.
