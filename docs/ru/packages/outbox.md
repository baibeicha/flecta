# outbox

Пакет `outbox` (`github.com/baibeicha/flecta/outbox`) реализует паттерн transactional outbox поверх `flecta/db` и `flecta/broker`.

Сообщения записываются в таблицу outbox в той же транзакции БД, что и бизнес-данные, а затем публикуются в брокер фоновым publisher'ом (at-least-once). При ошибках применяется экспоненциальный backoff, а после исчерпания `Section.MaxAttempts` сообщение переводится в dead-letter топик.

## Константы

- `DefaultMaxAttempts = 10` — число попыток доставки до DLQ по умолчанию.
- `DefaultBackoff = time.Second` — базовая пауза backoff по умолчанию.
- `DefaultMaxBackoff = time.Hour` — верхняя граница паузы backoff по умолчанию.
- `DefaultDLQSuffix = ".dlq"` — суффикс DLQ-топика по умолчанию (`<topic>.dlq`).

## Переменные

- `ErrMaxAttempts error = maxAttemptsError{}` — означает, что сообщение исчерпало `Section.MaxAttempts` и переведено в DLQ (код ошибки `outbox_max_attempts`).

## Функции

- `func Backoff(base, max time.Duration, attempts int) time.Duration` — вычисляет экспоненциальную паузу `base * 2^(attempts-1)`, ограниченную `max` (`0` при `base <= 0`).
- `func New(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger, opts ...Option) (*Outbox, error)` — создаёт экземпляр `Outbox`.
- `func NewDefault(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger) (*Outbox, error)` — невариадический конструктор для DI (`flecta.Of`).

## Типы

### Option

- `type Option func(*options)` — настраивает `Outbox` при создании.
- `func WithShard(index, total int) Option` — ограничивает выборку `RunOnce` и перенос в DLQ строками `id % total == index` (`total <= 1` отключает шардирование).

### Outbox

- `type Outbox struct` — менеджер transactional outbox и фоновый publisher.
- `func (o *Outbox) Migrate(ctx context.Context) error` — создаёт и мигрирует таблицу outbox для текущего SQL-диалекта.
- `func (o *Outbox) Add(ctx context.Context, tx *db.Tx, msgs ...broker.Message) error` — добавляет сообщения в таблицу outbox в рамках транзакции `tx`.
- `func (o *Outbox) RunOnce(ctx context.Context) (int, error)` — переносит исчерпавшие попытки сообщения в DLQ и публикует одну пачку готовых сообщений (использует `FOR UPDATE SKIP LOCKED` в PostgreSQL и MySQL 8).
- `func (o *Outbox) Start() error` — запускает фоновый цикл публикации.
- `func (o *Outbox) Stop(context.Context) error` — останавливает фоновый цикл публикации.
- `func (o *Outbox) Init(context.Context) error` — хук жизненного цикла DI (вызывает `Start`).
- `func (o *Outbox) Close() error` — закрывает outbox (вызывает `Stop`).
- `func (o *Outbox) Shutdown(ctx context.Context) error` — хук остановки DI (вызывает `Stop`).
- `func (o *Outbox) Stats(ctx context.Context) (Stats, error)` — собирает статистику по всей таблице для метрик.
- `func (o *Outbox) ListDead(ctx context.Context, limit int) ([]DeadMessage, error)` — возвращает список сообщений в DLQ.
- `func (o *Outbox) ReplayDead(ctx context.Context, limit int) (int64, error)` — сбрасывает сообщения из DLQ для повторной отправки.
- `func (o *Outbox) Purge(ctx context.Context, before time.Time) (int64, error)` — удаляет опубликованные сообщения старше `before`.
- `func (o *Outbox) PurgeDead(ctx context.Context, before time.Time) (int64, error)` — удаляет DLQ-сообщения старше `before`.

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
