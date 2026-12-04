# Пакет `web/health`

Путь импорта: `github.com/baibeicha/flecta/web/health`

Liveness- и readiness-эндпоинты для `flecta/web`.

## Типы и функции

### `Check`

```go
type Check func(ctx context.Context) error
```

Функция проверки здоровья.

### `CheckResult`

```go
type CheckResult struct {
    Name string
    Err  error
}
```

Результат выполнения одной именованной проверки здоровья.

### `Registry`

Потокобезопасный реестр именованных проверок `Check`.

#### `NewRegistry() *Registry`

Создаёт пустой `*Registry`.

#### `(r *Registry) Add(name string, c Check)`

Регистрирует проверку под именем `name`. Игнорирует `nil`.

#### `(r *Registry) Results(ctx context.Context) []CheckResult`

Выполняет все зарегистрированные проверки и возвращает результаты, отсортированные по имени. Возвращает `nil`, если `r == nil`.

#### `(r *Registry) Check(ctx context.Context) error`

Выполняет все проверки и возвращает объединённую ошибку (`errors.Join`), либо `nil`, если все проверки прошли.

### `Section`

Секция конфигурации, привязанная к `flecta.health`.

```go
type Section struct {
    LivePath  string `json:"live_path" default:"/healthz"`
    ReadyPath string `json:"ready_path" default:"/readyz"`
}
```

### `Controller`

Регистрирует HTTP-маршруты liveness и readiness.

#### `NewController(reg *Registry, cfg *Section) *Controller`

Создаёт `*Controller`. При `cfg == nil` устанавливает `LivePath` в `"/healthz"` и `ReadyPath` в `"/readyz"`.

#### `(c *Controller) Routes(r *web.Router)`

Регистрирует `GET`-обработчики на `c.cfg.LivePath` и `c.cfg.ReadyPath`:
- Liveness (`LivePath`): возвращает `200 OK` с `{"status": "ok"}`.
- Readiness (`ReadyPath`): запускает `c.reg.check(ctx)`. При успехе возвращает `200 OK` с `{"status": "ok"}`. При сбое логирует детали через `slog.Error` и возвращает `503 Service Unavailable` с `{"status": "unhealthy", "failing": [...]}` (без текста ошибок, чтобы не раскрывать DSN и учётные данные).

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.health`, `NewRegistry` и `NewController`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
