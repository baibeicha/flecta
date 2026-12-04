# broker

Пакет `broker` предоставляет универсальный интерфейс обмена сообщениями для `flecta` с минимальной семантикой: publish/subscribe, ключ маршрутизации, заголовки, группы потребителей и политика повторов/DLQ.

## Константы

### Стандартные заголовки

- `HeaderAttempt = "flecta-attempt"` — заголовок счётчика попыток доставки.
- `HeaderError = "flecta-error"` — короткое имя типа ошибки (например, `*errors.errorString`), передаваемое в DLQ вместо текста ошибки.
- `HeaderErrorCode = "flecta-error-code"` — машинный код ошибки (`ErrorCode()` при реализации, `"canceled"`, `"timeout"`, `"closed"` или `"error"`).
- `HeaderTopic = "flecta-original-topic"` — исходный топик, сохраняемый при переносе сообщения в retry или DLQ.
- `HeaderKey = "flecta-key"` — заголовок ключа сообщения.
- `HeaderCreated = "flecta-created-at"` — заголовок времени создания.
- `HeaderTraceID = "traceparent"` — заголовок W3C traceparent.

### Операции Observer

- `OpPublish = "publish"` — публикация сообщений через `Broker.Publish`.
- `OpHandle = "handle"` — вызов обработчика подписки.
- `OpRetry = "retry"` — переопубликация сообщения после ошибки обработчика.
- `OpDLQ = "dlq"` — публикация сообщения в dead-letter топик.

## Переменные

- `ErrClosed = errors.New("broker: closed")` — возвращается при обращении к закрытому брокеру.

## Типы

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

- `func (m Message) Clone() Message` — возвращает копию сообщения с копией карты `Headers`.
- `func (m Message) WithHeader(key, value string) Message` — возвращает копию сообщения с установленным заголовком.

### Handler и интерфейсы

- `type Handler func(ctx context.Context, m Message) error` — обработчик сообщения; `nil` означает ack, ошибка запускает retry/DLQ согласно `SubOptions`.
- `type Subscription interface { Close() error }` — активная подписка.
- `type Publisher interface { Publish(ctx context.Context, msgs ...Message) error }` — минимальный интерфейс публикации для outbox и хелперов.
- `type Broker interface` — основной интерфейс брокера, встраивающий `Publisher`:
  - `Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error)`
  - `Close(ctx context.Context) error`

### SubOptions и SubOption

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

- `func Workers(n int) SubOption` — задаёт число параллельных обработчиков (`n > 0`).
- `func MaxRetries(n int) SubOption` — задаёт максимальное число повторов до DLQ (`n >= 0`).
- `func RetryDelay(d time.Duration) SubOption` — задаёт паузу перед повтором (`d > 0`).
- `func WithDLQ(topic string) SubOption` — задаёт dead-letter топик.
- `func Buffer(n int) SubOption` — задаёт размер буфера подписки (`n > 0`).
- `func NormalizeSubOptions(opts []SubOption) SubOptions` — применяет опции поверх значений по умолчанию (`Workers: 1`, `MaxRetries: 3`, `RetryDelay: time.Second`, `Buffer: 64`).

### Observer и Event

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

- `func (f ObserverFunc) Observe(ctx context.Context, ev Event)` — реализует `Observer`.
- `func RegisterObserver(o Observer)` — регистрирует глобального наблюдателя (игнорирует `nil`).
- `func NotifyObservers(ctx context.Context, ev Event)` — синхронно рассылает событие всем зарегистрированным наблюдателям.

### Memory и MemorySubscription

- `type Memory struct` — in-process реализация `Broker` для тестов и монолитов. Подписчики одной группы делят сообщения (competing consumers), разные группы получают каждое сообщение, пустая группа создаёт уникальную анонимную группу (fan-out).
- `func NewMemory() *Memory` — создаёт новый in-memory брокер.
- `func (m *Memory) Publish(ctx context.Context, msgs ...Message) error` — доставляет сообщения подписчикам и уведомляет наблюдателей.
- `func (m *Memory) Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error)` — регистрирует обработчик и запускает воркеры.
- `func (m *Memory) Shutdown(ctx context.Context) error` — закрывает брокер (псевдоним для `Close`).
- `func (m *Memory) Close(context.Context) error` — закрывает брокер и все активные подписки.
- `type MemorySubscription struct` — активная подписка `Memory`.
- `func (s *MemorySubscription) Close() error` — отменяет подписку, удаляет её из брокера и ждёт завершения воркеров.

## Функции

- `func RetryMessage(m Message) Message` — увеличивает `Attempt` и обновляет `HeaderAttempt`.
- `func DLQMessage(m Message, cause error) Message` — подготавливает сообщение для DLQ: устанавливает `HeaderTopic`, `HeaderErrorCode` и `HeaderError` (без текста ошибки) и очищает `Topic`.
- `func ErrorCode(err error) string` — извлекает санитизированный машинный код ошибки (интерфейс `ErrorCode() string`, `"canceled"`, `"timeout"`, `"closed"` или `"error"`).
- `func ErrorType(err error) string` — возвращает санитизированное имя типа ошибки `err`.
- `func PublishJSON[T any](ctx context.Context, b Publisher, topic, key string, v T) error` — кодирует `v` в JSON и публикует с заголовком `content-type: application/json`.
- `func SubscribeJSON[T any](ctx context.Context, b Broker, topic, group string, h func(context.Context, T) error, opts ...SubOption) (Subscription, error)` — подписывается на `topic` и декодирует JSON в `T`.
