# Пакет `audit`

Путь импорта: `github.com/baibeicha/flecta/audit`

Аудит-логирование для приложений `flecta` с подключаемыми приёмниками (`slog`, брокер сообщений или пользовательский `Sink`), HTTP middleware и автоматической маскировкой метаданных.

## Типы

### `Event`

Одна запись аудита:

```go
type Event struct {
	Time       time.Time         `json:"time"`
	Actor      string            `json:"actor"`
	TenantID   string            `json:"tenant_id,omitempty"`
	Action     string            `json:"action"`
	Resource   string            `json:"resource"`
	Result     string            `json:"result"`
	PolicyHash string            `json:"policy_hash,omitempty"`
	RuleID     string            `json:"rule_id,omitempty"`
	Verdict    string            `json:"verdict,omitempty"`
	RequestID  string            `json:"request_id"`
	IP         string            `json:"ip"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}
```

Поля `Time`, `Actor`, `RequestID` и `IP` заполняются автоматически в `Logger.Log`, если они пусты. Необязательные поля `TenantID`, `PolicyHash`, `RuleID` и `Verdict` фиксируют контекст политики и выводятся в `NewSlogSink`, если не пусты. `Metadata` маскируется перед записью в приёмник.

### `Sink`

```go
type Sink interface {
	Write(ctx context.Context, ev Event) error
}
```

Приёмник событий аудита. `Write` вызывается синхронно.

### `SinkFunc`

```go
type SinkFunc func(context.Context, Event) error
```

Адаптирует функцию к интерфейсу `Sink`.

#### Методы

- `func (f SinkFunc) Write(ctx context.Context, ev Event) error` — вызывает `f(ctx, ev)`.

### `Section`

Секция конфигурации по пути `flecta.audit`:

```go
type Section struct {
	Enabled   bool     `json:"enabled" default:"false"`
	Topic     string   `json:"topic" default:"audit"`
	SkipPaths []string `json:"skip_paths"`
}
```

- `Enabled` — включает автоматический аудит HTTP-запросов через middleware.
- `Topic` — тема брокера для автоматического `BrokerSink`, если в графе есть `broker.Publisher` и не зарегистрирован явный `Sink`.
- `SkipPaths` — точные URL-пути, исключённые из аудита (например, health/metrics).

### `Option`

```go
type Option func(*Logger)
```

Настраивает `Logger`.

### `MiddlewareOption`

```go
type MiddlewareOption func(*middlewareOptions)
```

Настраивает `Logger.Middleware`.

### `Logger`

```go
type Logger struct {
	// неэкспортируемые поля
}
```

Аудит-логгер, обогащающий события и записывающий их в `Sink`.

#### Методы

- `func (l *Logger) Log(ctx context.Context, ev Event) error` — заполняет пустые `Time`, `Actor`, `RequestID` и `IP`, маскирует `Metadata` и передаёт `ev` в `Sink`.
- `func (l *Logger) Middleware(opts ...MiddlewareOption) web.Middleware` — возвращает HTTP middleware для записи событий аудита по запросам.

## Функции

- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` с секцией `flecta.audit`, `*Logger` и провайдером HTTP middleware.
- `func Enable()` — идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
- `func New(sink Sink, opts ...Option) *Logger` — создаёт `Logger` с указанным `sink`.
- `func WithActor(fn func(ctx context.Context) string) Option` — задаёт функцию извлечения актора из `context.Context`.
- `func WithClock(now func() time.Time) Option` — задаёт пользовательскую функцию времени для `Event.Time`.
- `func WithSkipPaths(paths ...string) MiddlewareOption` — исключает точные пути из HTTP middleware.
- `func WithAuditActions(actions ...string) MiddlewareOption` — ограничивает HTTP middleware указанными HTTP-методами/действиями.
- `func NewSlogSink(l *slog.Logger) Sink` — создаёт `Sink`, записывающий события аудита в `*slog.Logger`.
- `func NewBrokerSink(pub broker.Publisher, topic string) Sink` — создаёт `Sink`, публикующий события аудита в `broker.Publisher` в тему `topic` (по умолчанию `"audit"`).
