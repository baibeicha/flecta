# Пакет `lifecycle`

`import "github.com/baibeicha/flecta/lifecycle"`

Раннер приложения: сборка с таймаутом, ожидание сигналов ОС, graceful shutdown с таймаутом и проверки `Ready`/`Health`.

## Интерфейсы

### `Checker`
```go
type Checker interface {
	HealthCheck(ctx context.Context) error
}
```
Интерфейс компонента, поддерживающего проверку состояния здоровья.

## Типы

### `Option`
```go
type Option func(*Runner)
```
Опция настройки `Runner`.

### `Runner`
```go
type Runner struct { /* неэкспортируемые поля */ }
```
Управляет запуском, ожиданием сигнала и остановкой приложения.

#### Методы
- `func (r *Runner) Start(ctx context.Context) error` — Собирает приложение с учётом `buildTimeout`, собирает компоненты `Checker` и переводит раннер в состояние готовности.
- `func (r *Runner) Wait(ctx context.Context) error` — Блокируется до получения сигнала ОС (`signals`) или отмены `ctx`.
- `func (r *Runner) Stop(ctx context.Context) error` — Останавливает приложение с учётом `stopTimeout`. Идемпотентен.
- `func (r *Runner) Run(ctx context.Context) error` — Последовательно выполняет `Start`, `Wait` и `Stop`.
- `func (r *Runner) Ready() bool` — Сообщает, что приложение собрано и ещё не остановлено.
- `func (r *Runner) Health(ctx context.Context) error` — Запускает `HealthCheck` у всех собранных `Checker`; возвращает ошибку, если приложение не готово.

## Функции

- `func New(app *flecta.App, opts ...Option) *Runner` — Создаёт `Runner` с таймаутами по умолчанию (30s на сборку, 30s на остановку), сигналами `os.Interrupt`, `syscall.SIGTERM` и `slog.Default()`.
- `func Run(app *flecta.App, opts ...Option) error` — Создаёт `Runner` и запускает приложение до `SIGINT` или `SIGTERM`.
- `func WithBuildTimeout(d time.Duration) Option` — Ограничивает фазу сборки.
- `func WithStopTimeout(d time.Duration) Option` — Ограничивает фазу остановки.
- `func WithSignals(sig ...os.Signal) Option` — Задаёт сигналы для graceful shutdown.
- `func WithLogger(l *slog.Logger) Option` — Задаёт логгер раннера.
