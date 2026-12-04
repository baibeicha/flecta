# broker/kafka

Пакет `kafka` (`github.com/baibeicha/flecta/broker/kafka`) — драйвер Apache Kafka для `flecta/broker` на базе `franz-go`.

## Константы

### Значения по умолчанию для Section

- `DefaultClientID = "flecta"` — `client.id` Kafka по умолчанию.
- `DefaultGroup = "flecta"` — группа потребителей по умолчанию.
- `DefaultDLQSuffix = ".dlq"` — суффикс dead-letter топика по умолчанию.
- `DefaultRetrySuffix = ".retry"` — суффикс retry-топика по умолчанию.
- `DefaultRetries = 3` — число повторов до DLQ по умолчанию.
- `DefaultRetryDelay = time.Second` — пауза перед повтором по умолчанию.

### Механизмы SASL

- `SASLPlain = "plain"` — SASL/PLAIN.
- `SASLScramSHA256 = "scram-sha-256"` — SCRAM-SHA-256.
- `SASLScramSHA512 = "scram-sha-512"` — SCRAM-SHA-512.

## Функции

- `func Enable()` — регистрирует секцию конфига `flecta.kafka` и компонент `*Broker` в `flecta` (идемпотентно).
- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` для Kafka.

## Типы

### Broker

- `type Broker struct` — реализация `broker.Broker` для Kafka.
- `func New(cfg *Section, opts ...Option) (*Broker, error)` — создаёт Kafka-брокер с заданной конфигурацией `cfg` и опциями `Option`.
- `func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error` — публикует сообщения в Kafka и уведомляет `broker.Observer` (`OpPublish`).
- `func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error)` — подписывается на `topic` и `<topic><RetrySuffix>` в группе `group`. Запускает `SubOptions.Workers` горутин, коммитит смещения после каждой партии и управляет повторами/DLQ.
- `func (b *Broker) Close(ctx context.Context) error` — закрывает брокер и все активные подписки.
- `func (b *Broker) Shutdown(ctx context.Context) error` — закрывает брокер при остановке DI-контейнера.

### Option

- `type Option func(*Broker)` — настраивает `Broker` при создании.
- `func WithSASL(user, pass string) Option` — включает SASL/PLAIN с указанными учётными данными.
- `func WithTLS(cfg *tls.Config) Option` — включает TLS для соединений с брокерами.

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
