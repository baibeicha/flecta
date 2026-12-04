# broker/rabbitmq

Пакет `rabbitmq` (`github.com/baibeicha/flecta/broker/rabbitmq`) — драйвер RabbitMQ для `flecta/broker` на базе `amqp091-go`.

## Константы

- `DefaultExchange = "flecta"` — имя основного exchange по умолчанию.
- `DefaultExchangeType = "topic"` — тип exchange по умолчанию.
- `DefaultQueuePrefix = "flecta."` — префикс имени очередей по умолчанию.
- `DefaultDLQSuffix = ".dlq"` — суффикс DLQ по умолчанию.
- `DefaultRetries = 3` — число повторов до DLQ по умолчанию.
- `DefaultRetryDelay = time.Second` — пауза перед повтором по умолчанию.
- `DefaultPrefetch = 16` — значение prefetch канала по умолчанию.

## Функции

- `func Enable()` — регистрирует секцию конфига `flecta.rabbitmq` и компонент `*Broker` в `flecta` (идемпотентно).
- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` для RabbitMQ.

## Типы

### Broker

- `type Broker struct` — реализация `broker.Broker` для RabbitMQ.
- `func New(cfg *Section) (*Broker, error)` — подключается к RabbitMQ, объявляет основной exchange и alternate/dead-letter exchange `<exchange>.dlx`.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — последовательно публикует сообщения в основной exchange и уведомляет `broker.Observer` (`OpPublish`).
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — объявляет durable-очередь `<QueuePrefix><topic>.<group>` и DLQ-очередь `<QueuePrefix><topic><DLQSuffix>`, привязывает их и запускает `Workers` потребителей.
- `func (b *Broker) HealthCheck(context.Context) error` — проверяет, что соединение с RabbitMQ открыто.
- `func (b *Broker) Close(ctx context.Context) error` — закрывает все подписки и AMQP-соединение.
- `func (b *Broker) Shutdown(ctx context.Context) error` — закрывает брокер при остановке DI-контейнера.

### Subscription

- `type Subscription struct` — активная подписка RabbitMQ.
- `func (s *Subscription) Close() error` — отменяет потребителя, дожидается обработчиков и закрывает канал (идемпотентен; нельзя вызывать изнутри `Handler`).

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
