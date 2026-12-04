# events

Пакет `events` (`github.com/baibeicha/flecta/events`) — типизированная автономная внутрипроцессная шина событий. Подписка выполняется по Go-типу события без строковых топиков.

## Переменные

- `ErrClosed = errors.New("events: bus closed")` — возвращается при обращении к остановленной шине.
- `ErrBackpressure = errors.New("events: queue full")` — возвращается при переполнении асинхронной очереди с политикой `BackpressureError`.
- `ErrPublishCycle = errors.New("events: publish cycle")` — возвращается при превышении глубины реентерабельной публикации.

## Функции

- `func Emit[E any](ctx context.Context, em Emitter, e E) error` — публикует типизированное событие через `Emitter`.
- `func EventID(ctx context.Context) (string, bool)` — извлекает идентификатор текущего события из контекста (устанавливается `Trace()`).
- `func PublisherFor[E any](b *Bus) Publisher[E]` — адаптирует `*Bus` к `Publisher[E]`.

## Типы

### Bus

- `type Bus struct` — внутрипроцессная шина событий.
- `func New(opts ...Option) *Bus` — создаёт новую шину событий.
- `func (b *Bus) Publish[E any](ctx context.Context, ev E) error` — доставляет `ev` подписчикам типа `E`.
- `func (b *Bus) Emit(ctx context.Context, ev any) error` — доставляет событие, тип которого известен только в рантайме.
- `func (b *Bus) Subscribe[E any](fn func(ctx context.Context, e E) error, opts ...SubOption) (*Subscription, error)` — подписывает `fn` на события типа `E`.
- `func (b *Bus) SubscribeAny(t reflect.Type, fn func(ctx context.Context, v any) error, opts ...SubOption) (*Subscription, error)` — подписывает type-erased обработчик.
- `func (b *Bus) Running() int` — возвращает число активных воркер-горутин.
- `func (b *Bus) Shutdown(ctx context.Context) error` — закрывает приём, дренирует очередь и останавливает воркеров.

### Интерфейсы

- `type Emitter interface { Emit(ctx context.Context, e any) error }` — негенерик-интерфейс публикации, реализуемый `*Bus`.
- `type Publisher[E any] interface { Publish(ctx context.Context, e E) error }` — типизированный интерфейс публикатора для моков.

### Event и Middleware

```go
type Event struct {
	Type  reflect.Type
	Value any
	ID    uuid.UUID
	Time  time.Time
}

type Handler func(ctx context.Context, e Event) error
type Middleware func(next Handler) Handler
```

- `func Log(l *slog.Logger) Middleware` — логирует событие и ошибку доставки.
- `func Recover() Middleware` — преобразует панику обработчика в ошибку.
- `func Timeout(d time.Duration) Middleware` — ограничивает время обработки одного события.
- `func Trace() Middleware` — прокидывает идентификатор события в контекст.

### Option

- `type Option func(*busConfig)` — настраивает `Bus`.
- `func WithWorkers(n int) Option` — задаёт размер пула асинхронных воркеров (по умолчанию `GOMAXPROCS`).
- `func WithQueue(n int) Option` — задаёт ёмкость асинхронной очереди (по умолчанию `1024`).
- `func OnBackpressure(p Policy) Option` — задаёт политику переполнения асинхронной очереди.
- `func WithErrorHandler(fn func(ctx context.Context, e Event, err error)) Option` — задаёт обработчик ошибок для `Async` (по умолчанию `slog`).
- `func WithLogger(l *slog.Logger) Option` — задаёт логгер шины.
- `func WithMiddleware(mw ...Middleware) Option` — добавляет middleware шины.

### Policy и ErrorPolicy

```go
type Policy int
const (
	BackpressureError Policy = iota
	BackpressureDrop
	BackpressureBlock
)

type ErrorPolicy int
const (
	FailFast ErrorPolicy = iota
	JoinErrors
)
```

### SubOption и Subscription

- `type SubOption func(*subConfig)` — настраивает подписку.
- `func Async() SubOption` — доставляет события через пул воркеров с `context.WithoutCancel`.
- `func Join() SubOption` — объединяет ошибки всех синхронных обработчиков вместо fail-fast.
- `func Named(name string) SubOption` — задаёт имя подписки для диагностики.
- `func Priority(n int) SubOption` — задаёт порядок вызова (меньшее значение — раньше).
- `type Subscription struct` — активная подписка.
- `func (s *Subscription) Close() error` — отменяет подписку (идемпотентно).
- `func (s *Subscription) Name() string` — возвращает имя подписки для диагностики.
