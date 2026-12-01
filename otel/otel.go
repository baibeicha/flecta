// Package otel — OpenTelemetry для flecta: HTTP server и client spans, spans
// DB-, cache- и HTTP-клиентских операций, экспорт логов и метрик.
//
// Модуль не трогает ядро и подключается через штатные точки расширения:
// web.MiddlewareProvider, db.Observer, cache.Observer, httpc.Observer и
// http.RoundTripper.
//
// # Конфигурация
//
// Секция flecta.otel:
//
//	{
//	  "endpoint": "http://localhost:4318",
//	  "insecure": true,
//	  "service_name": "orders",
//	  "service_version": "1.4.0",
//	  "sample_ratio": 0.1,
//	  "logs": true,
//	  "metrics": true,
//	  "metric_interval": "30s"
//	}
//
// Endpoint — адрес OTLP/HTTP-коллектора: host:port ("localhost:4318") или
// полный URL ("https://collector.example/v1/traces"). Пустой Endpoint —
// штатный режим сборки без внешней сети: New создаёт no-op tracer provider,
// приложение поднимается, spans не пишутся. Поэтому *Telemetry можно
// регистрировать в графе компонентов безусловно.
//
// SampleRatio — доля сэмплируемых трейсов (0..1). Значения вне диапазона
// зажимаются, NaN трактуется как 1. Сэмплер ParentBased: решение входящего
// traceparent приоритетнее локальной доли, поэтому распределённый трейс не
// рвётся на сервисах с разными ratio.
//
// Logs и Metrics включают экспорт логов и метрик через OTel SDK. В
// конфигурации flecta обе подсистемы включены по умолчанию (default:"true"),
// а в нулевом значении Section — выключены: сборка через otel.Enable получает
// их вместе с трейсингом, а тот, кто создаёт Section литералом, включает
// нужные подсистемы явно. Второй ключ экспорта, как и у трейсинга, — непустой
// Endpoint: при пустом Endpoint провайдеры не создаются, а LogHandler и
// MeterProvider работают как no-op.
//
// MetricInterval — интервал периодического reader'а метрик (default:"30s");
// значения <= 0 заменяются на 30s.
//
// # Автоинструментация
//
// Если Endpoint непуст, New сам подключает наблюдателей:
//
//	db.RegisterObserver(t.DBObserver())
//	cache.RegisterObserver(t.CacheObserver())
//	httpc.RegisterObserver(t.HTTPClientObserver())
//
// поэтому операции DB, кэша и исходящих HTTP-запросов превращаются в
// client-spans без ручной регистрации. Наблюдатели db/cache/httpc хранят
// наблюдателя в глобальном списке, поэтому адаптеры регистрируются один раз
// на процесс, а получателем событий становится последний *Telemetry,
// созданный с автоинструментацией: дубли spans при повторной сборке
// приложения не появляются. Отключить автоинструментацию можно опцией
// WithAutoInstrument(false) — тогда наблюдатели подключаются вручную.
//
// # Логи
//
// LogHandler оборачивает существующий slog.Handler: запись пишется в next
// (если он не nil) и дополнительно экспортируется через OTel Logs SDK.
// Поля записи:
//
//	Severity, SeverityText — уровень (DEBUG/INFO/WARN/ERROR);
//	Body                   — сообщение;
//	trace_id, span_id      — span из контекста, если он есть (только
//	                         атрибутами: в otel/log v1.47 у Record нет
//	                         полей trace/span).
//
// Атрибуты: level и message (дубли полей — для коллекторов, читающих только
// атрибуты), trace_id и span_id, плюс все атрибуты slog, включая накопленные
// With. Группы разворачиваются в префикс ключа: WithGroup("http") и атрибут
// "method"="GET" дают http.method. Ошибки экспорта логирование не ломают:
// Emit не возвращает ошибку, а сбой отправки уходит в глобальный error
// handler OTel.
//
// Экспорт включается непустым Endpoint и Section.Logs; иначе LogHandler
// только делегирует next. next == nil допустим — записи тогда просто
// отбрасываются, когда экспорт выключен.
//
// # Метрики
//
// MeterProvider отдаёт metric.MeterProvider: OTLP/HTTP-экспортёр с
// периодическим reader'ом при непустом Endpoint и Section.Metrics, иначе
// no-op провайдер. Meter(name) — сокращение для MeterProvider().Meter(name).
// Интервал сбора — Section.MetricInterval, Shutdown останавливает reader и
// дописывает накопленные метрики.
//
// RegisterMetrics переносит метрики flecta в OTel. Реестр web/metrics не
// отдаёт значения иначе как текстом Prometheus, поэтому мост использует его
// метод Snapshot: один observable gauge flecta.metrics.value, где каждая
// серия — отдельный data point с атрибутами metric.name, metric.type и
// лейблами серии. Значение — значение сэмпла; для histogram это число
// наблюдений (sum и bucket-серии остаются в /metrics). Callback вызывается на
// каждом сборе, поэтому реестр читается только по требованию, а не
// копируется на каждом обновлении метрики.
//
// # Подключение
//
// otel.Enable() регистрирует секцию flecta.otel и компонент *Telemetry;
// функция идемпотентна. Middleware server-span'ов web.Server подхватывает
// автоматически — *Telemetry реализует web.MiddlewareProvider.
//
//	tel, err := otel.New(ctx, &otel.Section{
//		Endpoint: "http://localhost:4318",
//		Logs:     true,
//		Metrics:  true,
//	})
//	if err != nil {
//		return err
//	}
//	defer tel.Shutdown(context.WithoutCancel(ctx))
//
//	r.Use(tel.Middleware())
//
//	// Логи: запись остаётся в прежнем handler и дополнительно уходит в OTLP.
//	slog.SetDefault(slog.New(tel.LogHandler(slog.Default().Handler())))
//
//	// Метрики: снапшот реестра web/metrics уходит в OTLP раз в MetricInterval.
//	tel.RegisterMetrics(metricsRegistry)
//
// При WithAutoInstrument(false) остальные точки интеграции подключаются явно:
//
//	db.RegisterObserver(tel.DBObserver())
//	cache.RegisterObserver(tel.CacheObserver())
//	httpc.RegisterObserver(tel.HTTPClientObserver())
//	client := &http.Client{Transport: tel.WrapRoundTripper(http.DefaultTransport)}
//
// Наблюдатели db и cache глобальны и применяются к соединениям, созданным
// после регистрации, — подключайте их до инициализации БД. При DI-сборке
// (otel.Enable) *Telemetry разрешается из контейнера, а Middleware ставится
// в цепочку сервера автоматически.
package otel

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/httpc"
)

const (
	// tracerName — instrumentation scope модуля.
	tracerName = "github.com/baibeicha/flecta/otel"

	// defaultServiceName — service.name, если он не задан.
	defaultServiceName = "flecta"
)

// defaultPropagator — W3C Trace Context плюс Baggage: traceparent связывает
// сервисы, baggage переносит кросс-сервисные атрибуты.
var defaultPropagator = propagation.NewCompositeTextMapPropagator(
	propagation.TraceContext{},
	propagation.Baggage{},
)

// noopTracer выдаётся для нулевого *Telemetry, чтобы вызывающему коду не
// приходилось проверять nil перед каждым Tracer().
var noopTracer = noop.NewTracerProvider().Tracer(tracerName)

// Section — секция конфига flecta.otel.
type Section struct {
	// Endpoint — OTLP/HTTP-коллектор: host:port или полный URL.
	// Пусто — только in-memory/no-op: провайдер не создаётся.
	Endpoint string `json:"endpoint"`

	// Insecure отключает TLS у экспортёра (по умолчанию true).
	// Схема endpoint перекрывает флаг: http:// — всегда без TLS,
	// https:// — всегда с TLS.
	Insecure bool `json:"insecure" default:"true"`

	// ServiceName попадает в resource как service.name (по умолчанию flecta).
	ServiceName string `json:"service_name" default:"flecta"`

	// ServiceVersion попадает в resource как service.version, если задан.
	ServiceVersion string `json:"service_version"`

	// SampleRatio — доля сэмплируемых трейсов, 0..1 (0 — не сэмплировать).
	SampleRatio float64 `json:"sample_ratio" default:"1"`

	// Logs включает экспорт логов через OTel Logs SDK. В конфигурации
	// включён по умолчанию; в нулевом значении структуры — выключен.
	// Экспорт требует непустого Endpoint: см. LogHandler.
	Logs bool `json:"logs" default:"true"`

	// Metrics включает экспорт метрик через OTLP/HTTP. В конфигурации
	// включён по умолчанию; в нулевом значении структуры — выключен.
	// Экспорт требует непустого Endpoint: см. MeterProvider.
	Metrics bool `json:"metrics" default:"true"`

	// MetricInterval — интервал сбора и отправки метрик. Значения <= 0
	// заменяются на 30s.
	MetricInterval time.Duration `json:"metric_interval" default:"30s"`
}

// Telemetry — трейсер модуля и его точки интеграции.
//
// Нулевое значение безопасно: методы проверяют получателя, Tracer отдаёт
// no-op трейсер, а Middleware/WrapRoundTripper пропускают запросы без
// изменений. Shutdown идемпотентен.
type Telemetry struct {
	cfg        Section
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator

	// logger — логгер OTel Logs SDK; nil, когда экспорт логов выключен.
	logger otellog.Logger

	// meter — провайдер метрик; nil, когда экспорт метрик выключен.
	meter metric.MeterProvider

	shutdown      func(context.Context) error
	shutdownLogs  func(context.Context) error
	shutdownMeter func(context.Context) error

	// metricsOnce делает RegisterMetrics однократным.
	metricsOnce sync.Once

	stopOnce sync.Once
	stopErr  error
}

// Option настраивает *Telemetry, создаваемый New.
type Option func(*options)

// options — параметры New.
type options struct {
	autoInstrument bool
}

// WithAutoInstrument включает или выключает автоматическую регистрацию
// наблюдателей DB, кэша и HTTP-клиента. По умолчанию включена: New с непустым
// Endpoint сам подключает db.RegisterObserver, cache.RegisterObserver и
// httpc.RegisterObserver, поэтому приложению не нужно помнить о ручной
// регистрации.
//
// WithAutoInstrument(false) нужен, когда наблюдатели подключаются вручную
// (например, несколько *Telemetry с разными провайдерами) или когда
// автоинструментация мешает тестам.
func WithAutoInstrument(enabled bool) Option {
	return func(o *options) { o.autoInstrument = enabled }
}

// buildOptions собирает параметры New.
func buildOptions(opts []Option) options {
	o := options{autoInstrument: true}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// newSpanExporter создаёт экспортёр spans. Переменная позволяет тестам
// подменить OTLP/HTTP на in-memory экспортёр, не поднимая коллектор.
var newSpanExporter = func(ctx context.Context, opts ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
	return otlptracehttp.New(ctx, opts...)
}

// New создаёт трейсер с OTLP/HTTP-экспортёром и, если включены, провайдеры
// логов и метрик.
//
// При пустом Endpoint возвращается no-op трейсер: ошибки нет, сеть не
// используется, а spans не пишутся — приложение собирается и работает как
// обычно. Иначе создаётся OTLP/HTTP-экспортёр, tracer provider с
// ParentBased-сэмплером и resource с service.name/service.version; он же
// становится глобальным (otel.SetTracerProvider).
//
// В обоих режимах New ставит глобальные пропагаторы W3C TraceContext +
// Baggage (otel.SetTextMapPropagator).
//
// При непустом Endpoint New дополнительно подключает наблюдателей DB, кэша и
// HTTP-клиента (см. WithAutoInstrument): события этих подсистем становятся
// client-spans. Адаптеры регистрируются в глобальных хуках один раз на
// процесс, а получателем событий становится последний созданный *Telemetry.
//
// При непустом Endpoint и Section.Logs создаётся LoggerProvider с батчевым
// процессором, а при Section.Metrics — MeterProvider с периодическим
// reader'ом; оба закрываются Shutdown. В конфигурации flecta обе подсистемы
// включены по умолчанию (default:"true"), в нулевом значении Section
// выключены.
//
// nil-конфиг даёт значения по умолчанию: ServiceName "flecta", Insecure
// true, SampleRatio 1, Logs и Metrics true, MetricInterval 30s. Поля
// непустого конфига используются как есть (кроме пустого ServiceName),
// SampleRatio зажимается в 0..1, неположительный MetricInterval заменяется
// на 30s.
func New(ctx context.Context, cfg *Section, opts ...Option) (*Telemetry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	o := buildOptions(opts)
	section := withDefaults(cfg)
	t := &Telemetry{
		cfg:        section,
		propagator: defaultPropagator,
	}

	// Пропагаторы нужны и в no-op режиме: extract/inject остаются
	// W3C-совместимыми, если приложение позже подключит свой provider.
	otelapi.SetTextMapPropagator(defaultPropagator)

	if section.Endpoint == "" {
		t.tracer = noop.NewTracerProvider().Tracer(tracerName)
		return t, nil
	}

	ep, err := parseEndpoint(section)
	if err != nil {
		return nil, err
	}

	// Экспортёры создаются раньше провайдеров: при ошибке сборки не остаётся
	// ни фоновых горутин, ни незакрытых HTTP-клиентов.
	var logExporter sdklog.Exporter
	if section.Logs {
		logExporter, err = newLogExporter(ctx, logExporterOptions(ep)...)
		if err != nil {
			return nil, fmt.Errorf("otel: create OTLP/HTTP log exporter: %w", err)
		}
	}
	var metricExporter sdkmetric.Exporter
	if section.Metrics {
		metricExporter, err = newMetricExporter(ctx, metricExporterOptions(ep)...)
		if err != nil {
			shutdownExporter(ctx, logExporter)
			return nil, fmt.Errorf("otel: create OTLP/HTTP metric exporter: %w", err)
		}
	}
	spanExporter, err := newSpanExporter(ctx, traceExporterOptions(ep)...)
	if err != nil {
		shutdownExporter(ctx, logExporter)
		shutdownExporter(ctx, metricExporter)
		return nil, fmt.Errorf("otel: create OTLP/HTTP exporter: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(spanExporter),
		sdktrace.WithResource(newResource(section)),
		sdktrace.WithSampler(samplerFor(section.SampleRatio)),
	)
	t.tracer = tp.Tracer(tracerName)
	t.shutdown = tp.Shutdown

	if logExporter != nil {
		lp := newLoggerProvider(section, logExporter)
		t.logger = lp.Logger(loggerName)
		t.shutdownLogs = lp.Shutdown
	}
	if metricExporter != nil {
		mp := newMeterProvider(section, metricExporter)
		t.meter = mp
		t.shutdownMeter = mp.Shutdown
	}

	otelapi.SetTracerProvider(tp)

	if o.autoInstrument {
		t.autoInstrument()
	}
	return t, nil
}

// shutdownExporter закрывает экспортёр, созданный до ошибки сборки.
func shutdownExporter(ctx context.Context, exp interface {
	Shutdown(context.Context) error
}) {
	if exp != nil {
		_ = exp.Shutdown(ctx)
	}
}

// Shutdown останавливает провайдеры модуля: периодический reader метрик
// дописывает накопленное, очередь батчей логов и spans дописывается,
// экспортёры закрываются. Идемпотентен; при nil-получателе и в no-op режиме
// возвращает nil. Всегда возвращает результат первого вызова; ошибки
// провайдеров объединяются через errors.Join.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.stopOnce.Do(func() {
		var errs []error
		if t.shutdownMeter != nil {
			errs = append(errs, t.shutdownMeter(ctx))
		}
		if t.shutdownLogs != nil {
			errs = append(errs, t.shutdownLogs(ctx))
		}
		if t.shutdown != nil {
			errs = append(errs, t.shutdown(ctx))
		}
		t.stopErr = errors.Join(errs...)
	})
	return t.stopErr
}

// Tracer возвращает трейсер модуля; для nil-получателя — no-op трейсер.
func (t *Telemetry) Tracer() trace.Tracer {
	if t == nil || t.tracer == nil {
		return noopTracer
	}
	return t.tracer
}

// ─── автоинструментация ───────────────────────────────────────────────────

// spanHTTPClient — имя span'а исходящего HTTP-запроса, когда метод неизвестен.
const spanHTTPClient = "http.client"

var (
	// autoOnce защищает глобальные хуки db/cache/httpc от повторной
	// регистрации: их списки наблюдателей только дополняются, и каждый новый
	// *Telemetry давал бы дубль spans на каждое событие.
	autoOnce sync.Once

	// autoMu защищает autoTarget.
	autoMu sync.RWMutex

	// autoTarget — *Telemetry, получающий события глобальных хуков.
	autoTarget *Telemetry
)

// autoInstrument делает t получателем событий DB, кэша и HTTP-клиента и при
// первом вызове регистрирует адаптеры в соответствующих пакетах.
func (t *Telemetry) autoInstrument() {
	autoMu.Lock()
	autoTarget = t
	autoMu.Unlock()

	autoOnce.Do(func() {
		db.RegisterObserver(autoDBObserver{})
		cache.RegisterObserver(autoCacheObserver{})
		httpc.RegisterObserver(autoHTTPObserver{})
	})
}

// autoTelemetry возвращает активный получатель событий автоинструментации.
func autoTelemetry() *Telemetry {
	autoMu.RLock()
	defer autoMu.RUnlock()
	return autoTarget
}

// autoDBObserver делегирует события DB активному *Telemetry.
type autoDBObserver struct{}

// Observe реализует db.Observer.
func (autoDBObserver) Observe(ctx context.Context, ev db.Event) {
	if tel := autoTelemetry(); tel != nil {
		tel.DBObserver().Observe(ctx, ev)
	}
}

// autoCacheObserver делегирует события кэша активному *Telemetry.
type autoCacheObserver struct{}

// Observe реализует cache.Observer.
func (autoCacheObserver) Observe(ctx context.Context, ev cache.Event) {
	if tel := autoTelemetry(); tel != nil {
		tel.CacheObserver().Observe(ctx, ev)
	}
}

// autoHTTPObserver делегирует события HTTP-клиента активному *Telemetry.
type autoHTTPObserver struct{}

// Observe реализует httpc.Observer.
func (autoHTTPObserver) Observe(ctx context.Context, ev httpc.Event) {
	if tel := autoTelemetry(); tel != nil {
		tel.HTTPClientObserver().Observe(ctx, ev)
	}
}

// HTTPClientObserver возвращает наблюдателя исходящих HTTP-запросов: на
// каждую попытку создаётся client-span "http.client" (имя метода, если он
// задан) с атрибутами
//
//	http.method       — метод запроса;
//	http.url          — URL с замаскированным паролем;
//	http.status_code  — статус ответа, если он известен.
//
// Начало span'а сдвинуто на измеренную httpc.Event.Duration назад, поэтому в
// бэкенде видна реальная латентность запроса. Ошибка пишется событием
// exception, статус span'а становится Error (5xx — тоже ошибка).
func (t *Telemetry) HTTPClientObserver() httpc.Observer {
	return httpClientObserver{telemetry: t}
}

// httpClientObserver адаптирует *Telemetry к httpc.Observer.
type httpClientObserver struct{ telemetry *Telemetry }

// Observe реализует httpc.Observer.
func (o httpClientObserver) Observe(ctx context.Context, ev httpc.Event) {
	if o.telemetry == nil {
		return
	}

	name := ev.Method
	if name == "" {
		name = spanHTTPClient
	}

	attrs := make([]attribute.KeyValue, 0, 3)
	if ev.Method != "" {
		attrs = append(attrs, attrHTTPMethod.String(ev.Method))
	}
	if ev.URL != "" {
		attrs = append(attrs, attrHTTPURL.String(redactedURL(ev.URL)))
	}
	if ev.Status > 0 {
		attrs = append(attrs, attrHTTPStatusCode.Int(ev.Status))
	}

	_, span := o.telemetry.Tracer().Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithTimestamp(spanStart(ev.Duration)),
		trace.WithAttributes(attrs...),
	)
	switch {
	case ev.Err != nil:
		span.RecordError(ev.Err)
		span.SetStatus(codes.Error, ev.Err.Error())
	case ev.Status >= http.StatusInternalServerError:
		// 4xx — не ошибка трейсинга, 5xx — ошибка (как в WrapRoundTripper).
		span.SetStatus(codes.Error, fmt.Sprintf("HTTP %d", ev.Status))
	}
	span.End()
}

// redactedURL маскирует пароль в URL: значение уходит во внешний коллектор.
func redactedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Redacted()
}

// withDefaults применяет значения по умолчанию и нормализует секцию.
func withDefaults(cfg *Section) Section {
	if cfg == nil {
		return Section{
			Insecure:       true,
			ServiceName:    defaultServiceName,
			SampleRatio:    1,
			Logs:           true,
			Metrics:        true,
			MetricInterval: defaultMetricInterval,
		}
	}
	section := *cfg
	section.Endpoint = strings.TrimSpace(section.Endpoint)
	if section.ServiceName == "" {
		section.ServiceName = defaultServiceName
	}
	section.SampleRatio = normalizeRatio(section.SampleRatio)
	section.MetricInterval = metricInterval(section)
	return section
}

// normalizeRatio зажимает долю сэмплирования в 0..1; NaN — это 1.
func normalizeRatio(ratio float64) float64 {
	switch {
	case math.IsNaN(ratio):
		return 1
	case ratio < 0:
		return 0
	case ratio > 1:
		return 1
	}
	return ratio
}

// samplerFor собирает ParentBased-сэмплер с заданной корневой долей.
//
// ParentBased важен для распределённого трейсинга: если входящий traceparent
// уже помечен sampled (или не помечен), сервис следует этому решению, а
// SampleRatio применяется только к корневым трейсам.
func samplerFor(ratio float64) sdktrace.Sampler {
	var root sdktrace.Sampler
	switch {
	case ratio <= 0:
		root = sdktrace.NeverSample()
	case ratio >= 1:
		root = sdktrace.AlwaysSample()
	default:
		root = sdktrace.TraceIDRatioBased(ratio)
	}
	return sdktrace.ParentBased(root)
}

// newResource собирает resource сервиса поверх стандартного (process, host,
// telemetry.sdk) с атрибутами service.name/service.version.
func newResource(section Section) *resource.Resource {
	attrs := []attribute.KeyValue{semconv.ServiceName(section.ServiceName)}
	if section.ServiceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(section.ServiceVersion))
	}
	own := resource.NewWithAttributes(semconv.SchemaURL, attrs...)
	merged, err := resource.Merge(resource.Default(), own)
	if err != nil {
		// Конфликт schema URL не должен мешать трейсингу: атрибуты
		// сервиса важнее process/host из Default.
		return own
	}
	return merged
}

// endpointConfig — разобранный Section.Endpoint.
//
// Поддерживаются обе формы: host:port (путь /v1/<signal> дописывает
// WithEndpoint) и полный URL (путь используется как есть). Схема endpoint
// перекрывает Insecure: http:// всегда без TLS, https:// всегда с TLS.
type endpointConfig struct {
	// host — host:port, когда путь в Endpoint не задан.
	host string

	// url — полный URL экспорта, когда путь задан явно.
	url string

	// insecure — отключён ли TLS.
	insecure bool
}

// parseEndpoint разбирает Section.Endpoint в endpointConfig.
func parseEndpoint(section Section) (endpointConfig, error) {
	endpoint := strings.TrimSpace(section.Endpoint)
	if endpoint == "" {
		return endpointConfig{}, errors.New("otel: empty endpoint")
	}

	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil {
			return endpointConfig{}, fmt.Errorf("otel: invalid endpoint %q: %w", endpoint, err)
		}
		if u.Host == "" {
			return endpointConfig{}, fmt.Errorf("otel: invalid endpoint %q: empty host", endpoint)
		}

		insecure := section.Insecure
		switch u.Scheme {
		case "http":
			insecure = true
		case "https":
			insecure = false
		default:
			return endpointConfig{}, fmt.Errorf("otel: unsupported endpoint scheme %q", u.Scheme)
		}

		if strings.Trim(u.Path, "/") == "" {
			return endpointConfig{host: u.Host, insecure: insecure}, nil
		}
		return endpointConfig{url: endpoint, insecure: insecure}, nil
	}

	endpoint = strings.TrimRight(endpoint, "/")
	if endpoint == "" || strings.Contains(endpoint, "/") {
		return endpointConfig{}, fmt.Errorf("otel: endpoint %q must be host:port or a full URL", endpoint)
	}
	return endpointConfig{host: endpoint, insecure: section.Insecure}, nil
}

// exporterOptions переводит Section.Endpoint в опции OTLP/HTTP-экспортёра spans.
func exporterOptions(section Section) ([]otlptracehttp.Option, error) {
	ep, err := parseEndpoint(section)
	if err != nil {
		return nil, err
	}
	return traceExporterOptions(ep), nil
}

// traceExporterOptions собирает опции OTLP/HTTP-экспортёра spans.
func traceExporterOptions(ep endpointConfig) []otlptracehttp.Option {
	opts := make([]otlptracehttp.Option, 0, 2)
	if ep.url != "" {
		opts = append(opts, otlptracehttp.WithEndpointURL(ep.url))
	} else {
		opts = append(opts, otlptracehttp.WithEndpoint(ep.host))
	}
	if ep.insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	return opts
}

type moduleKey struct{}

// Module возвращает stateless-бандл otel (секция flecta.otel и *Telemetry).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("otel")),
		// Обёртка: DI не поддерживает вариативные конструкторы, а New
		// принимает опции.
		flecta.Of(func(ctx context.Context, cfg *Section) (*Telemetry, error) {
			return New(ctx, cfg)
		}),
	)
}

// Enable регистрирует модуль в приложении: секцию конфига flecta.otel и
// компонент *Telemetry. Идемпотентен до вызова flecta.ResetRegistry.
//
// Middleware серверных spans ставится в глобальную цепочку web.Server
// автоматически (web.MiddlewareProvider). Наблюдатели DB, кэша и HTTP-клиента
// подключаются в New (см. WithAutoInstrument), когда Endpoint непуст.
// Провайдеры логов и метрик создаются там же, если заданы Endpoint, Logs и
// Metrics; в конфигурации оба флага включены по умолчанию (default:"true").
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
