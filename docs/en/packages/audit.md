# Package `audit`

Import path: `github.com/baibeicha/flecta/audit`

Audit logging for `flecta` applications with pluggable sinks (`slog`, message broker, or custom), HTTP middleware, and automatic metadata redaction.

## Types

### `Event`

Represents a single audit record:

```go
type Event struct {
	Time       time.Time         `json:"time"`
	Actor      string            `json:"actor"`
	TenantID   string            `json:"tenant_id,omitempty"`
	Action     string            `json:"action"`
	Resource   string            `json:"resource"`
	Result     string            `json:"result"`
	PolicyHash string            `json:"policy_hash,omitempty"`
	RuleID     string            `json:"rule_id,omitempty"`
	Verdict    string            `json:"verdict,omitempty"`
	RequestID  string            `json:"request_id"`
	IP         string            `json:"ip"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}
```

`Time`, `Actor`, `RequestID`, and `IP` are populated automatically by `Logger.Log` if empty. `TenantID`, `PolicyHash`, `RuleID`, and `Verdict` record optional policy evaluation context and are emitted by `NewSlogSink` when non-empty. `Metadata` is redacted for sensitive keys before writing to the sink.

### `Sink`

```go
type Sink interface {
	Write(ctx context.Context, ev Event) error
}
```

Destination for audit events. `Write` is called synchronously.

### `SinkFunc`

```go
type SinkFunc func(context.Context, Event) error
```

Adapts a function to `Sink`.

#### Methods

- `func (f SinkFunc) Write(ctx context.Context, ev Event) error` — calls `f(ctx, ev)`.

### `Section`

Configuration section bound at `flecta.audit`:

```go
type Section struct {
	Enabled   bool     `json:"enabled" default:"false"`
	Topic     string   `json:"topic" default:"audit"`
	SkipPaths []string `json:"skip_paths"`
}
```

- `Enabled` — enables automatic HTTP request auditing middleware.
- `Topic` — broker topic used by the automatic `BrokerSink` when a `broker.Publisher` is present and no explicit `Sink` is registered.
- `SkipPaths` — exact URL paths excluded from auditing (e.g., health/metrics endpoints).

### `Option`

```go
type Option func(*Logger)
```

Configures `Logger`.

### `MiddlewareOption`

```go
type MiddlewareOption func(*middlewareOptions)
```

Configures `Logger.Middleware`.

### `Logger`

```go
type Logger struct {
	// unexported fields
}
```

Audit logger that enriches events and writes them to a `Sink`.

#### Methods

- `func (l *Logger) Log(ctx context.Context, ev Event) error` — fills missing `Time`, `Actor`, `RequestID`, and `IP`, redacts `Metadata`, and writes `ev` to the configured `Sink`.
- `func (l *Logger) Middleware(opts ...MiddlewareOption) web.Middleware` — returns HTTP middleware that records audit events for matching requests.

## Functions

- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundling `Section` (`flecta.audit`), `*Logger`, and the HTTP middleware provider.
- `func Enable()` — idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry`).
- `func New(sink Sink, opts ...Option) *Logger` — creates a `Logger` writing to `sink`.
- `func WithActor(fn func(ctx context.Context) string) Option` — sets a custom actor extractor from `context.Context`.
- `func WithClock(now func() time.Time) Option` — sets a custom clock function for `Event.Time`.
- `func WithSkipPaths(paths ...string) MiddlewareOption` — excludes exact paths from HTTP audit middleware.
- `func WithAuditActions(actions ...string) MiddlewareOption` — restricts HTTP audit middleware to specific HTTP methods/actions.
- `func NewSlogSink(l *slog.Logger) Sink` — creates a `Sink` that writes audit events to a `*slog.Logger`.
- `func NewBrokerSink(pub broker.Publisher, topic string) Sink` — creates a `Sink` that publishes audit events to `broker.Publisher` on `topic` (defaults to `"audit"` if empty).
