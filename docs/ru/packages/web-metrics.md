# Пакет `web/metrics`

Путь импорта: `github.com/baibeicha/flecta/web/metrics`

Сбор и экспозиция метрик в формате Prometheus для `flecta`.

## Конфигурация

### `Section`

Секция конфигурации, привязанная к `flecta.metrics`.

```go
type Section struct {
    Path      string        `json:"path" default:"/metrics"`
    Enabled   bool          `json:"enabled" default:"false"`
    MaxSeries int           `json:"max_series" default:"1000"`
    AllowCIDR []string      `json:"allow_cidr"`
    Token     config.Secret `json:"token"`
}
```

- `Path`: Путь экспозиции (должен начинаться с `"/"`, по умолчанию `"/metrics"`).
- `Enabled`: Включает маршрут `/metrics` (по умолчанию `false`).
- `MaxSeries`: Максимальное число уникальных серий на одну метрику (по умолчанию `1000`). Сверх лимита HTTP-серии сворачиваются в `route="other"`.
- `AllowCIDR`: Список IP-подсетей CIDR, которым разрешён доступ к `/metrics`.
- `Token`: Статический секретный токен, проверяемый по заголовкам `X-Metrics-Token` или `Authorization: Bearer`.

## Ошибки

- `ErrNilRegistry`: Возвращается из `New`, если `reg == nil`.
- `ErrInvalidPath`: Возвращается из `New`, если `Section.Path` не начинается с `"/"`.

## Типы и функции

### `Sample`

```go
type Sample struct {
    Name   string
    Type   string
    Labels map[string]string
    Value  float64
}
```

Снимок одной серии метрики (`Type` — `"counter"`, `"gauge"` или `"histogram"`, где `Value` для гистограммы — число наблюдений).

### `Registry`

Потокобезопасный реестр метрик в памяти (counter, gauge, histogram).

#### `NewRegistry() *Registry`

Создаёт пустой `*Registry` с `maxSeries = 1000`.

#### `(r *Registry) SetMaxSeries(n int)`

Задаёт лимит уникальных серий на метрику (`n <= 0` сбрасывает к `1000`).

#### `(r *Registry) Inc(name, help string, labels map[string]string)`

Увеличивает счётчик на `1`. Некорректные имена метрик/лейблов и зарезервированные лейблы (`__*`, `le`) игнорируются.

#### `(r *Registry) Set(name, help string, labels map[string]string, value float64)`

Устанавливает значение gauge.

#### `(r *Registry) Observe(name, help string, labels map[string]string, d time.Duration)`

Записывает длительность (в секундах) в гистограмму с границами `0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, +Inf`.

#### `(r *Registry) Snapshot() []Sample`

Возвращает отсортированную копию всех серий и runtime-метрик (`go_goroutines`, `go_memstats_alloc_bytes`). Возвращает `nil`, если `r == nil`.

#### `(r *Registry) Handler() http.Handler`

Возвращает `http.Handler`, отдающий метрики в формате Prometheus text `0.0.4` (`text/plain; version=0.0.4; charset=utf-8`).

#### `(r *Registry) Middleware() web.Middleware`

Возвращает HTTP-middleware, собирающее `flecta_http_requests_total{method,route,status}` и `flecta_http_request_duration_seconds{method,route,status}`. Для `route` используется `web.RoutePattern(ctx)` (или `"unmatched"`).

### `Endpoint`

Экспозиция HTTP-маршрута метрик с опциональной проверкой CIDR и токена.

#### `New(reg *Registry, cfg *Section) (*Endpoint, error)`

Создаёт `*Endpoint`, применяет значения по умолчанию, валидирует `Path` и `AllowCIDR`, а также применяет `MaxSeries` к `reg`.

#### `(e *Endpoint) Routes(r *web.Router)`

Регистрирует `GET cfg.Path`, если `cfg.Enabled == true`, оборачивая его в проверку CIDR/токена при их наличии.

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.metrics`, `NewRegistry`, `New` и наблюдателей для `broker`, `httpc`, `cache` и `db`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
