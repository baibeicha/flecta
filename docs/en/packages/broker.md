# broker

Package `broker` provides a universal messaging interface for `flecta` with minimal semantics: publish/subscribe, routing keys, headers, consumer groups, and retry/DLQ policies.

## Constants

### Standard Headers

- `HeaderAttempt = "flecta-attempt"` — delivery attempt counter header.
- `HeaderError = "flecta-error"` — short error type name (e.g., `*errors.errorString`) placed in DLQ headers instead of the raw error text.
- `HeaderErrorCode = "flecta-error-code"` — machine-readable error code (`ErrorCode()` if implemented, `"canceled"`, `"timeout"`, `"closed"`, or `"error"`).
- `HeaderTopic = "flecta-original-topic"` — original topic name preserved when moving messages to retry or DLQ topics.
- `HeaderKey = "flecta-key"` — message key header.
- `HeaderCreated = "flecta-created-at"` — creation timestamp header.
- `HeaderTraceID = "traceparent"` — W3C traceparent header.

### Observer Operations

- `OpPublish = "publish"` — message publication via `Broker.Publish`.
- `OpHandle = "handle"` — subscription handler invocation.
- `OpRetry = "retry"` — message republishing after a handler error.
- `OpDLQ = "dlq"` — message publication to a dead-letter topic.

## Variables

- `ErrClosed = errors.New("broker: closed")` — returned when operating on a closed broker.

## Types

### Message

```go
type Message struct {
	Topic     string
	Key       string
	Headers   map[string]string
	Body      []byte
	Attempt   int
	Timestamp time.Time
}
```

- `func (m Message) Clone() Message` — returns a copy of the message with a cloned `Headers` map.
- `func (m Message) WithHeader(key, value string) Message` — returns a cloned message with the specified header set.

### Handler & Interfaces

- `type Handler func(ctx context.Context, m Message) error` — processes a delivered message; `nil` acknowledges, an error triggers retry/DLQ according to `SubOptions`.
- `type Subscription interface { Close() error }` — represents an active subscription.
- `type Publisher interface { Publish(ctx context.Context, msgs ...Message) error }` — minimal publishing interface used by outbox and helpers.
- `type Broker interface` — full broker interface embedding `Publisher`:
  - `Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error)`
  - `Close(ctx context.Context) error`

### SubOptions & SubOption

```go
type SubOptions struct {
	Workers    int
	MaxRetries int
	RetryDelay time.Duration
	DLQTopic   string
	Buffer     int
}

type SubOption func(*SubOptions)
```

- `func Workers(n int) SubOption` — sets the number of concurrent workers (`n > 0`).
- `func MaxRetries(n int) SubOption` — sets the maximum retry attempts before DLQ (`n >= 0`).
- `func RetryDelay(d time.Duration) SubOption` — sets the delay before retrying (`d > 0`).
- `func WithDLQ(topic string) SubOption` — sets the dead-letter topic.
- `func Buffer(n int) SubOption` — sets the subscription buffer size (`n > 0`).
- `func NormalizeSubOptions(opts []SubOption) SubOptions` — applies options over defaults (`Workers: 1`, `MaxRetries: 3`, `RetryDelay: time.Second`, `Buffer: 64`).

### Observer & Event

```go
type Event struct {
	Broker   string
	Topic    string
	Group    string
	Op       string
	Attempt  int
	Duration time.Duration
	Err      error
}

type Observer interface {
	Observe(ctx context.Context, ev Event)
}

type ObserverFunc func(ctx context.Context, ev Event)
```

- `func (f ObserverFunc) Observe(ctx context.Context, ev Event)` — implements `Observer`.
- `func RegisterObserver(o Observer)` — registers a global observer (ignores `nil`).
- `func NotifyObservers(ctx context.Context, ev Event)` — synchronously dispatches an event to all registered observers.

### Memory & MemorySubscription

- `type Memory struct` — in-process `Broker` implementation for tests and monoliths. Subscribers in the same group share messages (competing consumers); different groups each receive every message; an empty group creates a unique anonymous group (fan-out).
- `func NewMemory() *Memory` — creates a new in-memory broker.
- `func (m *Memory) Publish(ctx context.Context, msgs ...Message) error` — delivers messages to matching subscribers and notifies observers.
- `func (m *Memory) Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error)` — registers a handler and starts worker goroutines.
- `func (m *Memory) Shutdown(ctx context.Context) error` — closes the broker (alias for `Close`).
- `func (m *Memory) Close(context.Context) error` — closes the broker and all active subscriptions.
- `type MemorySubscription struct` — active subscription on `Memory`.
- `func (s *MemorySubscription) Close() error` — cancels the subscription, removes it from the broker, and waits for workers to exit.

## Functions

- `func RetryMessage(m Message) Message` — increments `Attempt` and sets `HeaderAttempt`.
- `func DLQMessage(m Message, cause error) Message` — prepares a message for DLQ by setting `HeaderTopic`, `HeaderErrorCode`, and `HeaderError` (without raw error text) and clearing `Topic`.
- `func ErrorCode(err error) string` — extracts a sanitized machine-readable error code (`ErrorCode() string` interface, `"canceled"`, `"timeout"`, `"closed"`, or `"error"`).
- `func ErrorType(err error) string` — returns the sanitized Go type name of `err`.
- `func PublishJSON[T any](ctx context.Context, b Publisher, topic, key string, v T) error` — marshals `v` as JSON and publishes it with `content-type: application/json`.
- `func SubscribeJSON[T any](ctx context.Context, b Broker, topic, group string, h func(context.Context, T) error, opts ...SubOption) (Subscription, error)` — subscribes to `topic` and unmarshals JSON payloads into `T`.
