package otel

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/baibeicha/flecta/web/metrics"
)

// fakeMetricExporter — in-memory sdkmetric.Exporter: считает вызовы, но
// ничего не отправляет.
type fakeMetricExporter struct {
	mu        sync.Mutex
	exports   int
	shutdowns int
}

// Temporality реализует sdkmetric.Exporter.
func (e *fakeMetricExporter) Temporality(sdkmetric.InstrumentKind) metricdata.Temporality {
	return metricdata.CumulativeTemporality
}

// Aggregation реализует sdkmetric.Exporter.
func (e *fakeMetricExporter) Aggregation(sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.AggregationDefault{}
}

// Export реализует sdkmetric.Exporter.
func (e *fakeMetricExporter) Export(context.Context, *metricdata.ResourceMetrics) error {
	e.mu.Lock()
	e.exports++
	e.mu.Unlock()
	return nil
}

// ForceFlush реализует sdkmetric.Exporter.
func (e *fakeMetricExporter) ForceFlush(context.Context) error { return nil }

// Shutdown реализует sdkmetric.Exporter.
func (e *fakeMetricExporter) Shutdown(context.Context) error {
	e.mu.Lock()
	e.shutdowns++
	e.mu.Unlock()
	return nil
}

// counts возвращает число экспортов и shutdown'ов.
func (e *fakeMetricExporter) counts() (exports, shutdowns int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exports, e.shutdowns
}

// useFakeMetricExporter подменяет OTLP/HTTP-экспортёр метрик на in-memory:
// New не ходит в сеть, а Shutdown закрывает экспортёр.
func useFakeMetricExporter(t *testing.T) *fakeMetricExporter {
	t.Helper()
	exp := &fakeMetricExporter{}
	prev := newMetricExporter
	newMetricExporter = func(context.Context, ...otlpmetrichttp.Option) (sdkmetric.Exporter, error) {
		return exp, nil
	}
	t.Cleanup(func() { newMetricExporter = prev })
	return exp
}

// gaugePoints достаёт data points gauge'а с указанным именем.
func gaugePoints(t *testing.T, rm metricdata.ResourceMetrics, name string) []metricdata.DataPoint[float64] {
	t.Helper()
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			gauge, ok := m.Data.(metricdata.Gauge[float64])
			if !ok {
				t.Fatalf("metric %q data = %T, want Gauge[float64]", name, m.Data)
			}
			return gauge.DataPoints
		}
	}
	t.Fatalf("metric %q not collected", name)
	return nil
}

// pointString возвращает строковый атрибут data point'а.
func pointString(dp metricdata.DataPoint[float64], key attribute.Key) string {
	v, ok := dp.Attributes.Value(key)
	if !ok {
		return ""
	}
	return v.AsString()
}

// findPoint ищет data point по имени метрики и лейблам серии.
func findPoint(t *testing.T, points []metricdata.DataPoint[float64], name string, labels map[string]string) metricdata.DataPoint[float64] {
	t.Helper()
	for _, dp := range points {
		if pointString(dp, attrMetricName) != name {
			continue
		}
		match := true
		for key, want := range labels {
			if pointString(dp, attribute.Key(key)) != want {
				match = false
				break
			}
		}
		if match {
			return dp
		}
	}
	t.Fatalf("point %q%v not collected; points=%v", name, labels, points)
	return metricdata.DataPoint[float64]{}
}

func TestMeterProviderNoEndpointIsNoop(t *testing.T) {
	tel, err := New(context.Background(), &Section{Metrics: true}, WithAutoInstrument(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if tel.meter != nil || tel.shutdownMeter != nil {
		t.Fatal("empty endpoint must not create a meter provider")
	}
	if got := reflect.TypeOf(tel.MeterProvider()); got != reflect.TypeOf(metricnoop.NewMeterProvider()) {
		t.Fatalf("MeterProvider type = %v, want noop", got)
	}
	if tel.Meter("") == nil {
		t.Fatal("Meter must not return nil")
	}

	var nilTelemetry *Telemetry
	if got := reflect.TypeOf(nilTelemetry.MeterProvider()); got != reflect.TypeOf(metricnoop.NewMeterProvider()) {
		t.Fatalf("nil MeterProvider type = %v, want noop", got)
	}
	if _, err := nilTelemetry.Meter("").Float64ObservableGauge("probe"); err != nil {
		t.Fatalf("no-op meter: %v", err)
	}
}

func TestMeterProviderWithEndpointUsesExporter(t *testing.T) {
	exp := useFakeMetricExporter(t)

	tel, err := New(context.Background(), &Section{
		Endpoint:       "http://127.0.0.1:4318",
		Metrics:        true,
		MetricInterval: time.Minute,
	}, WithAutoInstrument(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, ok := tel.MeterProvider().(*sdkmetric.MeterProvider); !ok {
		t.Fatalf("MeterProvider = %T, want *sdkmetric.MeterProvider", tel.MeterProvider())
	}
	if tel.Meter("") == nil {
		t.Fatal("Meter must not return nil")
	}

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if _, shutdowns := exp.counts(); shutdowns == 0 {
		t.Fatal("Shutdown must close the metric exporter")
	}
}

// TestRegisterMetricsExportsSnapshot проверяет мост web/metrics → OTel:
// ручной reader собирает снапшот реестра как data points observable gauge.
func TestRegisterMetricsExportsSnapshot(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	tel := &Telemetry{
		cfg:           Section{ServiceName: "test"},
		meter:         mp,
		shutdownMeter: mp.Shutdown,
	}

	reg := metrics.NewRegistry()
	reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
	reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
	reg.Set("queue_depth", "Queue depth.", nil, 7)
	reg.Observe("orders_processing_seconds", "Processing time.", map[string]string{"op": "get"}, 25*time.Millisecond)

	tel.RegisterMetrics(reg)
	tel.RegisterMetrics(reg) // повторный вызов игнорируется

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}

	points := gaugePoints(t, rm, registryInstrument)

	counter := findPoint(t, points, "orders_created_total", map[string]string{"region": "eu"})
	if counter.Value != 2 {
		t.Fatalf("counter value = %v, want 2", counter.Value)
	}
	if got := pointString(counter, attrMetricType); got != "counter" {
		t.Fatalf("counter metric.type = %q", got)
	}

	gauge := findPoint(t, points, "queue_depth", nil)
	if gauge.Value != 7 {
		t.Fatalf("gauge value = %v, want 7", gauge.Value)
	}
	if got := pointString(gauge, attrMetricType); got != "gauge" {
		t.Fatalf("gauge metric.type = %q", got)
	}

	histogram := findPoint(t, points, "orders_processing_seconds", map[string]string{"op": "get"})
	if histogram.Value != 1 {
		t.Fatalf("histogram value = %v, want 1 (observations)", histogram.Value)
	}
	if got := pointString(histogram, attrMetricType); got != "histogram" {
		t.Fatalf("histogram metric.type = %q", got)
	}

	// Runtime-метрики экспозиции тоже попадают в снапшот.
	goroutines := findPoint(t, points, "go_goroutines", nil)
	if got := pointString(goroutines, attrMetricType); got != "gauge" {
		t.Fatalf("go_goroutines metric.type = %q", got)
	}
	if goroutines.Value <= 0 {
		t.Fatalf("go_goroutines = %v, want > 0", goroutines.Value)
	}

	// Мост регистрируется один раз: второго набора data points нет.
	var duplicates int
	for _, dp := range points {
		if pointString(dp, attrMetricName) == "queue_depth" {
			duplicates++
		}
	}
	if duplicates != 1 {
		t.Fatalf("queue_depth collected %d times, want 1", duplicates)
	}
}

// TestRegisterMetricsIgnoresNil проверяет безопасность nil-аргументов.
func TestRegisterMetricsIgnoresNil(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	tel := &Telemetry{cfg: Section{ServiceName: "test"}, meter: mp}

	tel.RegisterMetrics(nil)

	var nilTelemetry *Telemetry
	nilTelemetry.RegisterMetrics(metrics.NewRegistry())

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(rm.ScopeMetrics) != 0 {
		t.Fatalf("no registration expected, got %v", rm.ScopeMetrics)
	}
}

// TestRegisterMetricsUsesMeter проверяет, что мост регистрируется на meter
// модуля и создаёт инструмент нужного вида.
func TestRegisterMetricsUsesMeter(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	tel := &Telemetry{cfg: Section{ServiceName: "test"}, meter: mp}

	reg := metrics.NewRegistry()
	reg.Set("probe", "", nil, 1)
	tel.RegisterMetrics(reg)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(rm.ScopeMetrics) != 1 {
		t.Fatalf("scope metrics = %d, want 1", len(rm.ScopeMetrics))
	}
	if got := rm.ScopeMetrics[0].Scope.Name; got != meterName {
		t.Fatalf("scope name = %q, want %q", got, meterName)
	}
}

func TestMetricIntervalDefaults(t *testing.T) {
	if got := metricInterval(Section{}); got != 30*time.Second {
		t.Fatalf("metricInterval(empty) = %v, want 30s", got)
	}
	if got := metricInterval(Section{MetricInterval: -time.Second}); got != 30*time.Second {
		t.Fatalf("metricInterval(-1s) = %v, want 30s", got)
	}
	if got := metricInterval(Section{MetricInterval: 5 * time.Second}); got != 5*time.Second {
		t.Fatalf("metricInterval(5s) = %v, want 5s", got)
	}
	if got := withDefaults(nil).MetricInterval; got != 30*time.Second {
		t.Fatalf("nil config interval = %v, want 30s", got)
	}
	if got := withDefaults(&Section{MetricInterval: 2 * time.Second}).MetricInterval; got != 2*time.Second {
		t.Fatalf("config interval = %v, want 2s", got)
	}
	if got := withDefaults(&Section{}).MetricInterval; got != 30*time.Second {
		t.Fatalf("zero config interval = %v, want 30s", got)
	}
}

// TestMeterInstrumentKinds проверяет, что через Meter модуля можно создать
// инструменты, которые reader собирает (проверка рабочего провайдера).
func TestMeterInstrumentKinds(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	tel := &Telemetry{cfg: Section{ServiceName: "test"}, meter: mp}

	counter, err := tel.Meter("").Int64Counter("probe_total")
	if err != nil {
		t.Fatalf("counter: %v", err)
	}
	counter.Add(context.Background(), 3)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	var found bool
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "probe_total" {
				continue
			}
			found = true
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("probe_total data = %T", m.Data)
			}
			if len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 3 {
				t.Fatalf("probe_total points = %v", sum.DataPoints)
			}
		}
	}
	if !found {
		t.Fatal("probe_total not collected")
	}
}
