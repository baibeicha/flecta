# broker/kafka

Package `kafka` (`github.com/baibeicha/flecta/broker/kafka`) is the Apache Kafka driver for `flecta/broker` built on `franz-go`.

## Constants

### Section Defaults

- `DefaultClientID = "flecta"` — default Kafka `client.id`.
- `DefaultGroup = "flecta"` — default consumer group.
- `DefaultDLQSuffix = ".dlq"` — default dead-letter topic suffix.
- `DefaultRetrySuffix = ".retry"` — default retry topic suffix.
- `DefaultRetries = 3` — default retry count before DLQ.
- `DefaultRetryDelay = time.Second` — default delay before retrying.

### SASL Mechanisms

- `SASLPlain = "plain"` — SASL/PLAIN.
- `SASLScramSHA256 = "scram-sha-256"` — SCRAM-SHA-256.
- `SASLScramSHA512 = "scram-sha-512"` — SCRAM-SHA-512.

## Functions

- `func Enable()` — registers the `flecta.kafka` config section and `*Broker` component in `flecta` (idempotent).
- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundle for Kafka.

## Types

### Broker

- `type Broker struct` — Kafka implementation of `broker.Broker`.
- `func New(cfg *Section, opts ...Option) (*Broker, error)` — creates a new Kafka broker using `cfg` and optional `Option`s.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — publishes messages to Kafka and notifies `broker.Observer` (`OpPublish`).
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — subscribes to `topic` and `<topic><RetrySuffix>` in `group`. Runs `SubOptions.Workers` goroutines, commits offsets per batch, and handles retries/DLQ.
- `func (b *Broker) Close(ctx context.Context) error` — closes the broker and all active subscriptions.
- `func (b *Broker) Shutdown(ctx context.Context) error` — closes the broker on DI container shutdown.

### Option

- `type Option func(*Broker)` — configures `Broker` on creation.
- `func WithSASL(user, pass string) Option` — enables SASL/PLAIN with the given credentials.
- `func WithTLS(cfg *tls.Config) Option` — enables TLS for broker connections.

### Section

```go
type Section struct {
	Brokers        []string      `json:"brokers" validate:"required"`
	ClientID       string        `json:"client_id" default:"flecta"`
	Group          string        `json:"group" default:"flecta"`
	DLQSuffix      string        `json:"dlq_suffix" default:".dlq"`
	RetrySuffix    string        `json:"retry_suffix" default:".retry"`
	Retries        int           `json:"retries" default:"3"`
	RetryDelay     time.Duration `json:"retry_delay" default:"1s"`
	TLS            *TLSSection   `json:"tls"`
	AllowPlaintext bool          `json:"allow_plaintext"`
	SASL           *SASLSection  `json:"sasl"`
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

### SASLSection

```go
type SASLSection struct {
	Mechanism string        `json:"mechanism"`
	Username  string        `json:"username"`
	Password  config.Secret `json:"password"`
}
```
