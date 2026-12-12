# broker/nats

Package `nats` (`github.com/baibeicha/flecta/broker/nats`) is the NATS JetStream driver for `flecta/broker`.

## Constants

- `DefaultURL = "nats://localhost:4222"` — default NATS server URL.
- `DefaultStream = "FLECTA"` — default JetStream stream name.
- `DefaultDLQSuffix = ".dlq"` — default DLQ subject suffix.
- `DefaultRetries = 3` — default retry count before DLQ.
- `DefaultRetryDelay = time.Second` — default delay before redelivery.
- `DefaultMaxAge = 168 * time.Hour` — default message retention in the stream.

## Functions

- `func Enable()` — registers the `flecta.nats` config section and `*Broker` component in `flecta` (idempotent).
- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundle for NATS.

## Types

### Broker

- `type Broker struct` — concurrency-safe NATS JetStream implementation of `broker.Broker`.
- `func New(ctx context.Context, cfg *Section) (*Broker, error)` — connects to NATS and creates or updates the JetStream stream.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — publishes messages to JetStream, using `Message.Key` as `flecta-key` and `Nats-Msg-Id` (prefixed with topic) for deduplication, and notifies `broker.Observer`.
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — creates a durable pull consumer (`group` as durable name) on `topic` with retry/DLQ handling.
- `func (b *Broker) HealthCheck(context.Context) error` — checks that the NATS connection is active.
- `func (b *Broker) Close(ctx context.Context) error` — stops subscriptions, waits for handlers, and drains the connection (idempotent).
- `func (b *Broker) Shutdown(ctx context.Context) error` — closes the broker on DI container shutdown.

### Subscription

- `type Subscription struct` — active JetStream pull consumer subscription.
- `func (s *Subscription) Close() error` — stops the poll loop and waits for handlers to finish without deleting the durable consumer (idempotent).

### Section

```go
type Section struct {
	URL        string        `json:"url" default:"nats://localhost:4222"`
	Stream     string        `json:"stream" default:"FLECTA"`
	Subjects   []string      `json:"subjects"`
	DLQSuffix  string        `json:"dlq_suffix" default:".dlq"`
	Retries    int           `json:"retries" default:"3"`
	RetryDelay time.Duration `json:"retry_delay" default:"1s"`
	MaxAge     time.Duration `json:"max_age" default:"168h"`
	TLS        *TLSSection   `json:"tls"`
	CredsFile  string        `json:"creds_file"`
	Token      config.Secret `json:"token"`
	User       string        `json:"user"`
	Password   config.Secret `json:"password"`
}
```

### TLSSection

```go
type TLSSection struct {
	Enabled            bool   `json:"enabled"`
	CAFile             string `json:"ca_file"`
	CertFile           string `json:"cert_file"`
	KeyFile            string `json:"key_file"`
	ServerName         string `json:"server_name"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
}
```
