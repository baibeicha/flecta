# Пакет `web/ratelimit`

Путь импорта: `github.com/baibeicha/flecta/web/ratelimit`

In-memory middleware ограничения частоты запросов (token bucket) для `flecta/web`.

## Конфигурация

### `Section`

Секция конфигурации, привязанная к `flecta.ratelimit`.

```go
type Section struct {
    RPS       float64  `json:"rps" default:"10"`
    Burst     int      `json:"burst" default:"20"`
    KeyBy     string   `json:"key_by" default:"ip" validate:"oneof=ip subject"`
    SkipPaths []string `json:"skip_paths"`
}
```

- `RPS`: Скорость пополнения в запросах в секунду (по умолчанию `10`). Должно быть положительным конечным числом.
- `Burst`: Максимальная ёмкость бакета (по умолчанию `20`). Должно быть положительным.
- `KeyBy`: Стратегия ключа: `"ip"` (IP клиента через `web.ClientIP`) или `"subject"` (subject аутентифицированного principal с откатом к IP).
- `SkipPaths`: Точные пути `URL.Path`, исключённые из ограничения.

## Типы и функции

### `Limiter`

Потокобезопасный token-bucket лимитер с ленивым пополнением и периодической очисткой без фоновых горутин.

#### `New(cfg *Section) (*Limiter, error)`

Создаёт `*Limiter` с часами `time.Now`. Нулевые `RPS`, `Burst` и `KeyBy` заменяются значениями по умолчанию (`10`, `20`, `"ip"`).

#### `NewWithClock(cfg *Section, now func() time.Time) (*Limiter, error)`

Создаёт `*Limiter` с подменяемыми часами (при `nil` используется `time.Now`).

#### `(l *Limiter) MiddlewarePriority() int`

Возвращает `20` (выполняется после CORS).

#### `(l *Limiter) MiddlewareAfterAuth() bool`

Возвращает `true`, если `l != nil && l.keyBy == "subject"`, чтобы `web` разместил лимитер после `MWAuth`.

#### `(l *Limiter) Middleware() web.Middleware`

Возвращает `web.Middleware`. При превышении лимита выставляет заголовок `Retry-After` (в целых секундах, минимум `1`) и отвечает `429 Too Many Requests` (`"rate limit exceeded"`).

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.ratelimit` и `New`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
