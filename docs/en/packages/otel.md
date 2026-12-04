# Package `otel`

Import path: `github.com/baibeicha/flecta/otel`

OpenTelemetry integration (traces, logs, and metrics over OTLP/HTTP) for `flecta` applications, with HTTP server middleware, `http.RoundTripper` wrapping, `slog.Handler` bridge, `metrics.Registry` exporter, and automatic observers for DB, cache, and HTTP client.

## Types

### `Section`

Configuration section bound at `flecta.otel`:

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

- `Endpoint` — OTLP/HTTP collector (`host:port` or full URL). Empty disables exporters (no-op).
- `Insecure` — disables TLS when `true` (overridden by `http://` or `https://` scheme in `Endpoint`).
- `ServiceName` — `service.name` resource attribute.
- `ServiceVersion` — `service.version` resource attribute.
- `SampleRatio` — trace sampling ratio in `0..1`.
- `Logs` — enables OTel Logs SDK export (requires non-empty `Endpoint`).
- `Metrics` — enables OTel Metrics SDK export (requires non-empty `Endpoint`).
- `MetricInterval` — metric collection/export interval (`<= 0` defaults to `30s`).

### `Option`

```go
type Option func(*options)
```

Configures `*Telemetry` created by `New`.

### `Telemetry`

```go
type Telemetry struct {
	// unexported fields
}
```

Nil-safe telemetry container holding tracer, propagator, log exporter, and meter provider.

#### Methods

- `func (t *Telemetry) Shutdown(ctx context.Context) error` — idempotently shuts down trace, log, and metric providers.
- `func (t *Telemetry) Tracer() trace.Tracer` — returns the configured `trace.Tracer` (or a no-op tracer).
- `func (t *Telemetry) MeterProvider() metric.MeterProvider` — returns the configured `metric.MeterProvider` (or a no-op provider).
- `func (t *Telemetry) Meter(name string) metric.Meter` — returns a named `metric.Meter` from `MeterProvider()`.
- `func (t *Telemetry) RegisterMetrics(reg *metrics.Registry)` — idempotently bridges `flecta/metrics.Registry` samples to OTel observable gauges.
- `func (t *Telemetry) LogHandler(next slog.Handler) slog.Handler` — wraps `next` to also export `slog.Record`s to OTel Logs SDK when enabled.
- `func (t *Telemetry) MiddlewarePriority() int` — returns `15` for `web.Server` middleware ordering.
- `func (t *Telemetry) Middleware() web.Middleware` — returns HTTP server middleware that extracts trace context and starts server spans.
- `func (t *Telemetry) WrapRoundTripper(rt http.RoundTripper) http.RoundTripper` — wraps an `http.RoundTripper` to inject trace context and record client spans.
- `func (t *Telemetry) DBObserver() db.Observer` — returns a `db.Observer` that records database query spans.
- `func (t *Telemetry) CacheObserver() cache.Observer` — returns a `cache.Observer` that records cache operation spans.
- `func (t *Telemetry) HTTPClientObserver() httpc.Observer` — returns an `httpc.Observer` that records outbound HTTP client spans.

## Functions

- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundling `Section` (`flecta.otel`) and `*Telemetry`.
- `func Enable()` — idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry`).
- `func New(ctx context.Context, cfg *Section, opts ...Option) (*Telemetry, error)` — initializes `*Telemetry` from `cfg` and `opts`.
- `func WithAutoInstrument(enabled bool) Option` — enables or disables automatic registration of DB, cache, and HTTP client observers (enabled by default).
