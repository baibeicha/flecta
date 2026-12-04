# broker/rabbitmq

Package `rabbitmq` (`github.com/baibeicha/flecta/broker/rabbitmq`) is the RabbitMQ driver for `flecta/broker` built on `amqp091-go`.

## Constants

- `DefaultExchange = "flecta"` — default main exchange name.
- `DefaultExchangeType = "topic"` — default exchange type.
- `DefaultQueuePrefix = "flecta."` — default queue name prefix.
- `DefaultDLQSuffix = ".dlq"` — default DLQ suffix.
- `DefaultRetries = 3` — default retry count before DLQ.
- `DefaultRetryDelay = time.Second` — default delay before retrying.
- `DefaultPrefetch = 16` — default channel prefetch count.

## Functions

- `func Enable()` — registers the `flecta.rabbitmq` config section and `*Broker` component in `flecta` (idempotent).
- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundle for RabbitMQ.

## Types

### Broker

- `type Broker struct` — RabbitMQ implementation of `broker.Broker`.
- `func New(cfg *Section) (*Broker, error)` — connects to RabbitMQ, declares the main exchange and `<exchange>.dlx` alternate/dead-letter exchange.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — publishes messages sequentially to the main exchange and notifies `broker.Observer` (`OpPublish`).
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — declares a durable queue `<QueuePrefix><topic>.<group>` and DLQ queue `<QueuePrefix><topic><DLQSuffix>`, binds them, and starts `Workers` consumers.
- `func (b *Broker) HealthCheck(context.Context) error` — checks that the RabbitMQ connection is open.
- `func (b *Broker) Close(ctx context.Context) error` — closes all subscriptions and the AMQP connection.
- `func (b *Broker) Shutdown(ctx context.Context) error` — closes the broker on DI container shutdown.

### Subscription

- `type Subscription struct` — active RabbitMQ subscription.
- `func (s *Subscription) Close() error` — cancels the consumer, waits for handlers, and closes the channel (idempotent; must not be called from inside `Handler`).

### Section

```go
type Section struct {
	URL           config.Secret `json:"url"`
	AllowInsecure bool          `json:"allow_insecure" default:"false"`
	Exchange      string        `json:"exchange" default:"flecta"`
	ExchangeType  string        `json:"exchange_type" default:"topic"`
	QueuePrefix   string        `json:"queue_prefix" default:"flecta."`
	DLQSuffix     string        `json:"dlq_suffix" default:".dlq"`
	Retries       int           `json:"retries" default:"3"`
	RetryDelay    time.Duration `json:"retry_delay" default:"1s"`
	Prefetch      int           `json:"prefetch" default:"16"`
}
```
