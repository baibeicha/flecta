# broker/events

Package `events` (`github.com/baibeicha/flecta/broker/events`) bridges the typed in-process event bus (`flecta/events`) with the message broker (`flecta/broker`) in both directions.

## Types

### Option

```go
type Option func(*options)
```

Configures the bridge. Both `ToBroker` and `FromBroker` accept `Option`; options not applicable to a given direction are ignored.

- `func WithKey(fn func(any) string) Option` — computes `broker.Message.Key` from the event value (`ToBroker` only).
- `func WithHeaders(fn func(any) map[string]string) Option` — adds custom headers on top of `content-type: application/json` (`ToBroker` only).
- `func WithErrors(ch chan error) Option` — sets a buffered error channel for non-blocking error reporting; if full or unset, errors are logged via `slog`.
- `func WithLogger(l *slog.Logger) Option` — sets the bridge logger (defaults to `slog.Default()`).
- `func WithSubscribeOptions(sub ...broker.SubOption) Option` — passes `broker.SubOption` values to the broker subscription (`FromBroker` only).
- `func WithBusOptions(sub ...flectaEvents.SubOption) Option` — passes `flectaEvents.SubOption` values to the bus subscription (`ToBroker` only).

## Functions

- `func ToBroker[T any](ctx context.Context, bus *flectaEvents.Bus, b broker.Publisher, topic string, opts ...Option) (func(), error)` — subscribes to events of type `T` on `bus`, encodes them as JSON, and publishes them to `topic` via `b`. Encoding/publishing errors are reported to `WithErrors` or logged without failing local bus delivery. Returns an idempotent unsubscribe function.
- `func FromBroker[T any](ctx context.Context, b broker.Broker, bus *flectaEvents.Bus, topic, group string, opts ...Option) (broker.Subscription, error)` — subscribes to `topic` on `b` via `broker.SubscribeJSON[T]` and publishes decoded values to `bus`. Decoding and bus publishing errors are returned to the broker for retry/DLQ handling.
