# outbox

Package `outbox` (`github.com/baibeicha/flecta/outbox`) implements the transactional outbox pattern on top of `flecta/db` and `flecta/broker`.

Messages are written to the outbox table in the same database transaction as business data, then published asynchronously by a background publisher (at-least-once). Failed deliveries use exponential backoff and move to a dead-letter topic after `Section.MaxAttempts`.

## Constants

- `DefaultMaxAttempts = 10` — default maximum delivery attempts before DLQ.
- `DefaultBackoff = time.Second` — default base backoff duration.
- `DefaultMaxBackoff = time.Hour` — default maximum backoff duration.
- `DefaultDLQSuffix = ".dlq"` — default DLQ topic suffix (`<topic>.dlq`).

## Variables

- `ErrMaxAttempts error = maxAttemptsError{}` — indicates a message exhausted `Section.MaxAttempts` and was moved to DLQ (error code `outbox_max_attempts`).

## Functions

- `func Backoff(base, max time.Duration, attempts int) time.Duration` — computes exponential backoff `base * 2^(attempts-1)` capped at `max` (`0` if `base <= 0`).
- `func New(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger, opts ...Option) (*Outbox, error)` — creates an `Outbox` instance.
- `func NewDefault(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger) (*Outbox, error)` — non-variadic constructor for DI (`flecta.Of`).

## Types

### Option

- `type Option func(*options)` — configures `Outbox` on creation.
- `func WithShard(index, total int) Option` — restricts `RunOnce` and DLQ processing to rows where `id % total == index` (`total <= 1` disables sharding).

### Outbox

- `type Outbox struct` — transactional outbox manager and background publisher.
- `func (o *Outbox) Migrate(ctx context.Context) error` — creates/migrates the outbox table for the current SQL dialect.
- `func (o *Outbox) Add(ctx context.Context, tx *db.Tx, msgs ...broker.Message) error` — inserts messages into the outbox table within `tx`.
- `func (o *Outbox) RunOnce(ctx context.Context) (int, error)` — moves exhausted messages to DLQ and publishes one batch of ready messages (using `FOR UPDATE SKIP LOCKED` on PostgreSQL and MySQL 8).
- `func (o *Outbox) Start() error` — starts the background publisher loop.
- `func (o *Outbox) Stop(context.Context) error` — stops the background publisher loop.
- `func (o *Outbox) Init(context.Context) error` — DI lifecycle hook (calls `Start`).
- `func (o *Outbox) Close() error` — closes the outbox (calls `Stop`).
- `func (o *Outbox) Shutdown(ctx context.Context) error` — DI lifecycle shutdown hook (calls `Stop`).
- `func (o *Outbox) Stats(ctx context.Context) (Stats, error)` — returns table-wide `Stats` for metrics.
- `func (o *Outbox) ListDead(ctx context.Context, limit int) ([]DeadMessage, error)` — lists dead-lettered messages.
- `func (o *Outbox) ReplayDead(ctx context.Context, limit int) (int64, error)` — resets dead-lettered messages for redelivery.
- `func (o *Outbox) Purge(ctx context.Context, before time.Time) (int64, error)` — deletes published messages older than `before`.
- `func (o *Outbox) PurgeDead(ctx context.Context, before time.Time) (int64, error)` — deletes dead-lettered messages older than `before`.

### DeadMessage

```go
type DeadMessage struct {
	ID        int64
	Topic     string
	Key       string
	Headers   map[string]string
	Body      []byte
	Attempts  int
	LastError string
	CreatedAt time.Time
}
```

### Section

```go
type Section struct {
	Table       string        `json:"table" default:"flecta_outbox"`
	Batch       int           `json:"batch" default:"100"`
	Interval    time.Duration `json:"interval" default:"1s"`
	MaxAttempts int           `json:"max_attempts" default:"10"`
	Backoff     time.Duration `json:"backoff" default:"1s"`
	MaxBackoff  time.Duration `json:"max_backoff" default:"1h"`
	DeadLetter  string        `json:"dead_letter"`
}
```

### Stats

```go
type Stats struct {
	Pending   int64
	Ready     int64
	Dead      int64
	Published int64
	Oldest    time.Duration
}
```
