# broker/events

Пакет `events` (`github.com/baibeicha/flecta/broker/events`) связывает типизированную шину событий (`flecta/events`) и брокер сообщений (`flecta/broker`) в обоих направлениях.

## Типы

### Option

```go
type Option func(*options)
```

Настраивает мост. `ToBroker` и `FromBroker` принимают общий набор `Option`; неприменимые к направлению опции игнорируются.

- `func WithKey(fn func(any) string) Option` — вычисляет `broker.Message.Key` по значению события (только для `ToBroker`).
- `func WithHeaders(fn func(any) map[string]string) Option` — добавляет заголовки поверх `content-type: application/json` (только для `ToBroker`).
- `func WithErrors(ch chan error) Option` — задаёт буферизованный канал для неблокирующей отправки ошибок; если канал переполнен или не задан, ошибки пишутся в `slog`.
- `func WithLogger(l *slog.Logger) Option` — задаёт логгер моста (по умолчанию `slog.Default()`).
- `func WithSubscribeOptions(sub ...broker.SubOption) Option` — передаёт `broker.SubOption` подписке брокера (только для `FromBroker`).
- `func WithBusOptions(sub ...flectaEvents.SubOption) Option` — передаёт `flectaEvents.SubOption` подписке шины (только для `ToBroker`).

## Функции

- `func ToBroker[T any](ctx context.Context, bus *flectaEvents.Bus, b broker.Publisher, topic string, opts ...Option) (func(), error)` — подписывается на события типа `T` в `bus`, кодирует их в JSON и публикует в `topic` через `b`. Ошибки кодирования и публикации отправляются в `WithErrors` или в лог, не нарушая локальную доставку в шине. Возвращает идемпотентную функцию отписки.
- `func FromBroker[T any](ctx context.Context, b broker.Broker, bus *flectaEvents.Bus, topic, group string, opts ...Option) (broker.Subscription, error)` — подписывается на `topic` в `b` через `broker.SubscribeJSON[T]` и публикует декодированные значения в `bus`. Ошибки декодирования и публикации в шину возвращаются брокеру для обработки политикой повторов/DLQ.
