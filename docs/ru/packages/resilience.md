# Пакет `resilience`

`import "github.com/baibeicha/flecta/resilience"`

Независимые от протокола политики устойчивости: повторные попытки (retry/backoff), таймаут на попытку, circuit breaker и bulkhead (ограничение конкурентности).

## Ошибки

- `ErrOpen` — Цепь разомкнута, вызов отклонён без выполнения.

## Типы

### `PermanentError`
```go
type PermanentError struct{ Err error }
```
Помечает ошибку как неретраибельную.
- `func (e *PermanentError) Error() string`
- `func (e *PermanentError) Unwrap() error`

### `Backoff`
```go
type Backoff func(attempt int) time.Duration
```
Вычисляет паузу перед попыткой `attempt` (нумерация с 1).

### `Option`
```go
type Option func(*Policy)
```
Настройка `Policy`.

### `Policy`
```go
type Policy struct { /* неэкспортируемые поля */ }
```
Применяет набор политик устойчивости к вызову функции.

#### Методы
- `func (p *Policy) Do(ctx context.Context, fn func(context.Context) error) error` — Выполняет `fn` согласно политике (bulkhead, circuit breaker, таймаут и повторы). Если `p == nil`, вызывает `fn(ctx)` напрямую.
- `func (p *Policy) String() string` — Возвращает строковое описание политики для логов.

### `Breaker`
```go
type Breaker struct { /* неэкспортируемые поля */ }
```
Circuit breaker с half-open пробой.

#### Методы
- `func (b *Breaker) Allow() bool` — Сообщает, разрешён ли вызов.
- `func (b *Breaker) Success()` — Фиксирует успешный вызов и замыкает цепь.
- `func (b *Breaker) Failure()` — Фиксирует неуспешный вызов и размыкает цепь при достижении `maxFailures` (или сразу из состояния half-open).
- `func (b *Breaker) Reset()` — Переводит breaker в закрытое состояние и сбрасывает счётчик ошибок.
- `func (b *Breaker) CancelProbe()` — Освобождает слот half-open пробы, если вызывающий отменил операцию до фактического выполнения RPC.
- `func (b *Breaker) State() string` — Возвращает состояние: `"closed"`, `"open"` или `"half-open"`.

## Функции

- `func Permanent(err error) error` — Оборачивает `err` в `*PermanentError`, запрещая повторы. Возвращает `nil`, если `err == nil`.
- `func IsPermanent(err error) bool` — Проверяет, содержит ли `err` ошибку `*PermanentError`.
- `func Constant(d time.Duration) Backoff` — Возвращает `Backoff` с фиксированной паузой.
- `func Exponential(base, max time.Duration) Backoff` — Возвращает экспоненциальный `Backoff` (`base * 2^(attempt-1)`, не более `max`). По умолчанию `50ms` и `5s` при неположительных значениях.
- `func New(opts ...Option) *Policy` — Создаёт `Policy` (по умолчанию `Exponential(50*time.Millisecond, 5*time.Second)`).
- `func NewBreaker(maxFailures int, cooldown time.Duration) *Breaker` — Создаёт `Breaker` (по умолчанию 5 ошибок и 30s при неположительных значениях).
- `func Retry(attempts int, backoff Backoff) Option` — Задаёт число повторов (после первой попытки) и стратегию пауз.
- `func Timeout(d time.Duration) Option` — Ограничивает время каждой попытки.
- `func CircuitBreaker(maxFailures int, cooldown time.Duration) Option` — Включает circuit breaker.
- `func Bulkhead(size int) Option` — Ограничивает число одновременных вызовов.
