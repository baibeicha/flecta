# broker/nats

Пакет `nats` (`github.com/baibeicha/flecta/broker/nats`) — драйвер NATS JetStream для `flecta/broker`.

## Константы

- `DefaultURL = "nats://localhost:4222"` — адрес NATS по умолчанию.
- `DefaultStream = "FLECTA"` — имя JetStream stream по умолчанию.
- `DefaultDLQSuffix = ".dlq"` — суффикс DLQ-топика по умолчанию.
- `DefaultRetries = 3` — число повторов до DLQ по умолчанию.
- `DefaultRetryDelay = time.Second` — пауза перед повторной доставкой по умолчанию.
- `DefaultMaxAge = 168 * time.Hour` — срок хранения сообщений в stream по умолчанию.

## Функции

- `func Enable()` — регистрирует секцию конфига `flecta.nats` и компонент `*Broker` в `flecta` (идемпотентно).
- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` для NATS.

## Типы

### Broker

- `type Broker struct` — потокобезопасная реализация `broker.Broker` поверх NATS JetStream.
- `func New(ctx context.Context, cfg *Section) (*Broker, error)` — подключается к NATS и создаёт или дополняет JetStream stream.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — публикует сообщения в JetStream (используя `Message.Key` как `flecta-key` и `Nats-Msg-Id` с префиксом топика для дедупликации) и уведомляет `broker.Observer`.
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — создаёт durable pull-консьюмера (`group` как durable-имя) на `topic` с поддержкой повторов и DLQ.
- `func (b *Broker) HealthCheck(context.Context) error` — проверяет, что соединение с NATS активно.
- `func (b *Broker) Close(ctx context.Context) error` — останавливает подписки, дожидается обработчиков и закрывает соединение через `Drain` (идемпотентно).
- `func (b *Broker) Shutdown(ctx context.Context) error` — закрывает брокер при остановке DI-контейнера.

### Subscription

- `type Subscription struct` — активная подписка JetStream-консьюмера.
- `func (s *Subscription) Close() error` — останавливает poll-loop и ждёт завершения обработчиков, не удаляя durable-консьюмера (идемпотентно).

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
