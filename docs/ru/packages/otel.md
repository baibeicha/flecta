# Пакет `otel`

Путь импорта: `github.com/baibeicha/flecta/otel`

Интеграция с OpenTelemetry (трейсы, логи и метрики по OTLP/HTTP) для приложений `flecta`: HTTP server middleware, обёртка `http.RoundTripper`, мост для `slog.Handler`, экспорт `metrics.Registry` и автоматические наблюдатели для БД, кэша и HTTP-клиента.

## Типы

### `Section`

Секция конфигурации по пути `flecta.otel`:

```go
type Section struct {
	Endpoint       string        `json:"endpoint"`
	Insecure       bool          `json:"insecure" default:"true"`
	ServiceName    string        `json:"service_name" default:"flecta"`
	ServiceVersion string        `json:"service_version"`
	SampleRatio    float64       `json:"sample_ratio" default:"1"`
	Logs           bool          `json:"logs" default:"true"`
	Metrics        bool          `json:"metrics" default:"true"`
	MetricInterval time.Duration `json:"metric_interval" default:"30s"`
}
```

- `Endpoint` — адрес OTLP/HTTP-коллектора (`host:port` или полный URL). Пустое значение отключает экспорт (no-op).
- `Insecure` — отключает TLS при `true` (перекрывается схемой `http://` или `https://` в `Endpoint`).
- `ServiceName` — атрибут ресурса `service.name`.
- `ServiceVersion` — атрибут ресурса `service.version`.
- `SampleRatio` — доля сэмплируемых трейсов в диапазоне `0..1`.
- `Logs` — включает экспорт логов через OTel Logs SDK (требует непустого `Endpoint`).
- `Metrics` — включает экспорт метрик через OTel Metrics SDK (требует непустого `Endpoint`).
- `MetricInterval` — интервал сбора и отправки метрик (`<= 0` заменяется на `30s`).

### `Option`

```go
type Option func(*options)
```

Настраивает `*Telemetry`, создаваемый `New`.

### `Telemetry`

```go
type Telemetry struct {
	// неэкспортируемые поля
}
```

Безопасный для `nil` контейнер телеметрии с трейсером, пропагатором, экспортёром логов и провайдером метрик.

#### Методы

- `func (t *Telemetry) Shutdown(ctx context.Context) error` — идемпотентно завершает работу провайдеров трейсов, логов и метрик.
- `func (t *Telemetry) Tracer() trace.Tracer` — возвращает настроенный `trace.Tracer` (или no-op трейсер).
- `func (t *Telemetry) MeterProvider() metric.MeterProvider` — возвращает настроенный `metric.MeterProvider` (или no-op провайдер).
- `func (t *Telemetry) Meter(name string) metric.Meter` — возвращает именованный `metric.Meter` из `MeterProvider()`.
- `func (t *Telemetry) RegisterMetrics(reg *metrics.Registry)` — идемпотентно связывает метрики `flecta/metrics.Registry` с OTel observable gauges.
- `func (t *Telemetry) LogHandler(next slog.Handler) slog.Handler` — оборачивает `next` для экспорта записей `slog.Record` в OTel Logs SDK при включённой опции.
- `func (t *Telemetry) MiddlewarePriority() int` — возвращает `15` для упорядочивания middleware в `web.Server`.
- `func (t *Telemetry) Middleware() web.Middleware` — возвращает HTTP server middleware, извлекающее контекст трассировки и создающее server-спаны.
- `func (t *Telemetry) WrapRoundTripper(rt http.RoundTripper) http.RoundTripper` — оборачивает `http.RoundTripper` для инъекции контекста трассировки и записи client-спанов.
- `func (t *Telemetry) DBObserver() db.Observer` — возвращает `db.Observer` для записи спанов запросов к БД.
- `func (t *Telemetry) CacheObserver() cache.Observer` — возвращает `cache.Observer` для записи спанов операций кэша.
- `func (t *Telemetry) HTTPClientObserver() httpc.Observer` — возвращает `httpc.Observer` для записи спанов исходящих HTTP-запросов.

## Функции

- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` с секцией `flecta.otel` и `*Telemetry`.
- `func Enable()` — идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
- `func New(ctx context.Context, cfg *Section, opts ...Option) (*Telemetry, error)` — инициализирует `*Telemetry` из `cfg` и `opts`.
- `func WithAutoInstrument(enabled bool) Option` — включает или отключает автоматическую регистрацию наблюдателей БД, кэша и HTTP-клиента (по умолчанию включена).
