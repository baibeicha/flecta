package otel

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/baibeicha/flecta/web/metrics"
)

const (
	// meterName — instrumentation scope метрик модуля.
	meterName = tracerName

	// defaultMetricInterval — интервал сбора метрик, если он не задан.
	defaultMetricInterval = 30 * time.Second

	// registryInstrument — observable gauge, через который снапшот реестра
	// web/metrics уходит в OTel.
	registryInstrument = "flecta.metrics.value"

	// registryInstrumentDesc — описание registryInstrument.
	registryInstrumentDesc = "Current value of a metric from the flecta metrics registry."
)

// noopMeterProvider — общий no-op провайдер: у него нет состояния, поэтому
// его можно отдавать всем получателям без экспорта.
var noopMeterProvider = metricnoop.NewMeterProvider()

// newMetricExporter создаёт экспортёр метрик. Переменная позволяет тестам
// подменить OTLP/HTTP на in-memory экспортёр, не поднимая коллектор.
var newMetricExporter = func(ctx context.Context, opts ...otlpmetrichttp.Option) (sdkmetric.Exporter, error) {
	return otlpmetrichttp.New(ctx, opts...)
}

// metricExporterOptions собирает опции OTLP/HTTP-экспортёра метрик.
func metricExporterOptions(ep endpointConfig) []otlpmetrichttp.Option {
	opts := make([]otlpmetrichttp.Option, 0, 2)
	if ep.url != "" {
		opts = append(opts, otlpmetrichttp.WithEndpointURL(ep.url))
	} else {
		opts = append(opts, otlpmetrichttp.WithEndpoint(ep.host))
	}
	if ep.insecure {
		opts = append(opts, otlpmetrichttp.WithInsecure())
	}
	return opts
}

// newMeterProvider собирает MeterProvider с периодическим reader'ом и
// resource сервиса.
func newMeterProvider(section Section, exp sdkmetric.Exporter) *sdkmetric.MeterProvider {
	reader := sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(metricInterval(section)))
	return sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(reader),
		sdkmetric.WithResource(newResource(section)),
	)
}

// metricInterval возвращает действующий интервал сбора метрик.
func metricInterval(section Section) time.Duration {
	if section.MetricInterval > 0 {
		return section.MetricInterval
	}
	return defaultMetricInterval
}

// MeterProvider возвращает провайдер метрик модуля.
//
// При непустом Endpoint и Section.Metrics это OTLP/HTTP-экспортёр с
// периодическим reader'ом (интервал — Section.MetricInterval, по умолчанию
// 30s). Иначе, как и на nil-получателе, — no-op провайдер: метрики не
// пишутся, сеть не используется, фоновые горутины не запускаются.
//
// Shutdown останавливает reader и дописывает накопленные метрики.
func (t *Telemetry) MeterProvider() metric.MeterProvider {
	if t == nil || t.meter == nil {
		return noopMeterProvider
	}
	return t.meter
}

// Meter возвращает meter с указанным именем; пустое имя заменяется на имя
// модуля. Для nil-получателя — meter no-op провайдера.
func (t *Telemetry) Meter(name string) metric.Meter {
	if name == "" {
		name = meterName
	}
	return t.MeterProvider().Meter(name)
}

// RegisterMetrics переносит метрики реестра flecta в OTel.
//
// Реестр web/metrics не отдаёт значения иначе как текстом Prometheus, поэтому
// мост использует metrics.Registry.Snapshot: один observable gauge
// flecta.metrics.value, в котором каждая серия — отдельный data point с
// атрибутами metric.name (имя метрики), metric.type (counter/gauge/histogram)
// и лейблами серии. Значение — значение сэмпла; для histogram это число
// наблюдений, sum и bucket-серии остаются в Prometheus-экспозиции.
//
// Callback вызывается на каждом сборе периодическим reader'ом, поэтому
// реестр читается только по требованию. Мост регистрируется один раз на
// *Telemetry: повторный вызов (в том числе с другим реестром) игнорируется.
// nil-реестр и nil-получатель ничего не делают.
func (t *Telemetry) RegisterMetrics(reg *metrics.Registry) {
	if t == nil || reg == nil {
		return
	}
	t.metricsOnce.Do(func() {
		_, err := t.Meter(meterName).Float64ObservableGauge(
			registryInstrument,
			metric.WithDescription(registryInstrumentDesc),
			metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
				for _, sample := range reg.Snapshot() {
					o.Observe(sample.Value, metric.WithAttributeSet(sampleAttributes(sample)))
				}
				return nil
			}),
		)
		if err != nil {
			// Инструмент с фиксированным именем и типом SDK дедуплицирует,
			// поэтому ошибка возможна только при конфликте с чужим
			// инструментом. Тогда мост остаётся выключенным, а приложение
			// продолжает работать.
			return
		}
	})
}

// sampleAttributes переводит сэмпл реестра в набор атрибутов OTel.
func sampleAttributes(sample metrics.Sample) attribute.Set {
	attrs := make([]attribute.KeyValue, 0, len(sample.Labels)+2)
	attrs = append(attrs,
		attrMetricName.String(sample.Name),
		attrMetricType.String(sample.Type),
	)
	for name, value := range sample.Labels {
		attrs = append(attrs, attribute.String(name, value))
	}
	return attribute.NewSet(attrs...)
}
