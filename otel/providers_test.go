package otel

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// useFakeLogExporter подменяет OTLP/HTTP-экспортёр логов на in-memory.
func useFakeLogExporter(t *testing.T) *memoryLogExporter {
	t.Helper()
	exp := &memoryLogExporter{}
	prev := newLogExporter
	newLogExporter = func(context.Context, ...otlploghttp.Option) (sdklog.Exporter, error) {
		return exp, nil
	}
	t.Cleanup(func() { newLogExporter = prev })
	return exp
}

// TestNewBuildsLogAndMetricProviders проверяет, что непустой Endpoint плюс
// флаги Logs/Metrics создают оба провайдера и Shutdown их закрывает.
func TestNewBuildsLogAndMetricProviders(t *testing.T) {
	metricExp := useFakeMetricExporter(t)
	useFakeLogExporter(t)

	tel, err := New(context.Background(), &Section{
		Endpoint:       "http://127.0.0.1:4318",
		ServiceName:    "orders",
		Logs:           true,
		Metrics:        true,
		MetricInterval: time.Minute,
	}, WithAutoInstrument(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if tel.logger == nil {
		t.Fatal("Logs is on: logger must be created")
	}
	if tel.shutdownLogs == nil {
		t.Fatal("Logs is on: logger provider must be closed by Shutdown")
	}
	if _, ok := tel.MeterProvider().(*sdkmetric.MeterProvider); !ok {
		t.Fatalf("MeterProvider = %T, want *sdkmetric.MeterProvider", tel.MeterProvider())
	}

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if _, shutdowns := metricExp.counts(); shutdowns == 0 {
		t.Fatal("Shutdown must close the metric exporter")
	}
	// Идемпотентность: повторный Shutdown не делает второй попытки.
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("second shutdown: %v", err)
	}
	if _, shutdowns := metricExp.counts(); shutdowns != 1 {
		t.Fatalf("metric exporter shutdowns = %d, want 1", shutdowns)
	}
}

// TestNewLogAndMetricFlagsOff проверяет, что нулевые Logs/Metrics выключают
// подсистемы даже при непустом Endpoint: экспортёры не создаются.
func TestNewLogAndMetricFlagsOff(t *testing.T) {
	var logCalled, metricCalled bool
	prevLog, prevMetric := newLogExporter, newMetricExporter
	newLogExporter = func(context.Context, ...otlploghttp.Option) (sdklog.Exporter, error) {
		logCalled = true
		return nil, errors.New("log exporter must not be created")
	}
	newMetricExporter = func(context.Context, ...otlpmetrichttp.Option) (sdkmetric.Exporter, error) {
		metricCalled = true
		return nil, errors.New("metric exporter must not be created")
	}
	t.Cleanup(func() {
		newLogExporter, newMetricExporter = prevLog, prevMetric
	})

	tel, err := New(context.Background(), &Section{
		Endpoint: "http://127.0.0.1:4318",
	}, WithAutoInstrument(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if logCalled || metricCalled {
		t.Fatalf("exporters created with flags off: log=%v metric=%v", logCalled, metricCalled)
	}
	if tel.logger != nil || tel.shutdownLogs != nil {
		t.Fatal("Logs is off: logger provider must not be created")
	}
	if tel.meter != nil || tel.shutdownMeter != nil {
		t.Fatal("Metrics is off: meter provider must not be created")
	}
	if got := reflect.TypeOf(tel.MeterProvider()); got != reflect.TypeOf(metricnoop.NewMeterProvider()) {
		t.Fatalf("MeterProvider = %v, want noop", got)
	}
}

// TestNewExporterErrorClosesBuiltExporters проверяет, что ошибка создания
// экспортёра не оставляет открытых провайдеров.
func TestNewExporterErrorClosesBuiltExporters(t *testing.T) {
	metricExp := useFakeMetricExporter(t)
	useFakeLogExporter(t)

	prev := newSpanExporter
	newSpanExporter = func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return nil, errors.New("trace exporter is down")
	}
	t.Cleanup(func() { newSpanExporter = prev })

	tel, err := New(context.Background(), &Section{
		Endpoint: "http://127.0.0.1:4318",
		Logs:     true,
		Metrics:  true,
	}, WithAutoInstrument(false))
	if err == nil {
		_ = tel.Shutdown(context.Background())
		t.Fatal("want error")
	}
	if tel != nil {
		t.Fatal("telemetry must be nil on error")
	}
	if _, shutdowns := metricExp.counts(); shutdowns == 0 {
		t.Fatal("metric exporter must be closed on build error")
	}
}
