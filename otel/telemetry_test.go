package otel

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"testing"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta"
)

// newTestTelemetry собирает Telemetry поверх in-memory экспортёра:
// spans доступны сразу, без сети и батчинга.
func newTestTelemetry(t *testing.T) (*Telemetry, *tracetest.InMemoryExporter) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(exp),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return &Telemetry{
		cfg:        Section{ServiceName: "test", SampleRatio: 1},
		tracer:     tp.Tracer(tracerName),
		propagator: defaultPropagator,
		shutdown:   tp.Shutdown,
	}, exp
}

// spanAttr ищет атрибут по ключу.
func spanAttr(sp sdktrace.ReadOnlySpan, key attribute.Key) (attribute.Value, bool) {
	for _, kv := range sp.Attributes() {
		if kv.Key == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

// requireStringAttr проверяет строковый атрибут span'а.
func requireStringAttr(t *testing.T, sp sdktrace.ReadOnlySpan, key attribute.Key, want string) {
	t.Helper()
	v, ok := spanAttr(sp, key)
	if !ok {
		t.Fatalf("span %q: attribute %q missing; attrs=%v", sp.Name(), key, sp.Attributes())
	}
	if got := v.AsString(); got != want {
		t.Fatalf("span %q: %q = %q, want %q", sp.Name(), key, got, want)
	}
}

// requireIntAttr проверяет числовой атрибут span'а.
func requireIntAttr(t *testing.T, sp sdktrace.ReadOnlySpan, key attribute.Key, want int64) {
	t.Helper()
	v, ok := spanAttr(sp, key)
	if !ok {
		t.Fatalf("span %q: attribute %q missing; attrs=%v", sp.Name(), key, sp.Attributes())
	}
	if got := v.AsInt64(); got != want {
		t.Fatalf("span %q: %q = %d, want %d", sp.Name(), key, got, want)
	}
}

// getSpans возвращает завершённые spans экспортёра в виде ReadOnlySpan:
// tracetest.InMemoryExporter отдаёт SpanStub'ы, поэтому берём Snapshot.
func getSpans(exp *tracetest.InMemoryExporter) []sdktrace.ReadOnlySpan {
	stubs := exp.GetSpans()
	out := make([]sdktrace.ReadOnlySpan, len(stubs))
	for i := range stubs {
		out[i] = stubs[i].Snapshot()
	}
	return out
}

// exceptionMessage возвращает exception.message первого события exception.
func exceptionMessage(sp sdktrace.ReadOnlySpan) string {
	for _, ev := range sp.Events() {
		if ev.Name != "exception" {
			continue
		}
		for _, kv := range ev.Attributes {
			if kv.Key == "exception.message" {
				return kv.Value.AsString()
			}
		}
	}
	return ""
}

// resourceString ищет строковый атрибут resource'а.
func resourceString(res *resource.Resource, key string) (string, bool) {
	for _, kv := range res.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString(), true
		}
	}
	return "", false
}

func TestResourceServiceAttributes(t *testing.T) {
	res := newResource(Section{ServiceName: "orders", ServiceVersion: "1.2.3"})
	if got, ok := resourceString(res, "service.name"); !ok || got != "orders" {
		t.Fatalf("service.name = %q (ok=%v), want orders", got, ok)
	}
	if got, ok := resourceString(res, "service.version"); !ok || got != "1.2.3" {
		t.Fatalf("service.version = %q (ok=%v), want 1.2.3", got, ok)
	}

	noVersion := newResource(Section{ServiceName: "orders"})
	if got, ok := resourceString(noVersion, "service.version"); ok {
		t.Fatalf("service.version must be omitted, got %q", got)
	}
}

// testSpanContext — валидный sampled-контекст из W3C-примера.
func testSpanContext(t *testing.T) trace.SpanContext {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	if err != nil {
		t.Fatalf("trace id: %v", err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatalf("span id: %v", err)
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
}

func TestNewNoEndpointIsNoop(t *testing.T) {
	tel, err := New(context.Background(), &Section{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	_, span := tel.Tracer().Start(context.Background(), "probe")
	if span.IsRecording() {
		t.Fatal("empty endpoint must give a no-op tracer")
	}
	if span.SpanContext().IsValid() {
		t.Fatal("no-op span must not have a valid span context")
	}
	span.End()

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestNewNilConfigDefaults(t *testing.T) {
	tel, err := New(context.Background(), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if tel.cfg.ServiceName != defaultServiceName {
		t.Fatalf("service name = %q, want %q", tel.cfg.ServiceName, defaultServiceName)
	}
	if !tel.cfg.Insecure {
		t.Fatal("insecure must default to true")
	}
	if tel.cfg.SampleRatio != 1 {
		t.Fatalf("sample ratio = %v, want 1", tel.cfg.SampleRatio)
	}
	if tel.cfg.Endpoint != "" {
		t.Fatalf("endpoint = %q, want empty", tel.cfg.Endpoint)
	}
}

func TestNewNormalizesSection(t *testing.T) {
	tel, err := New(context.Background(), &Section{
		Endpoint:       "  ",
		ServiceName:    "",
		ServiceVersion: "1.2.3",
		SampleRatio:    math.NaN(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if tel.cfg.Endpoint != "" {
		t.Fatalf("endpoint = %q, want empty", tel.cfg.Endpoint)
	}
	if tel.cfg.ServiceName != defaultServiceName {
		t.Fatalf("service name = %q, want %q", tel.cfg.ServiceName, defaultServiceName)
	}
	if tel.cfg.SampleRatio != 1 {
		t.Fatalf("NaN ratio = %v, want 1", tel.cfg.SampleRatio)
	}
	if got := normalizeRatio(-0.5); got != 0 {
		t.Fatalf("normalizeRatio(-0.5) = %v, want 0", got)
	}
	if got := normalizeRatio(2); got != 1 {
		t.Fatalf("normalizeRatio(2) = %v, want 1", got)
	}
}

func TestNewWithEndpointBuildsRecordingTracer(t *testing.T) {
	tel, err := New(context.Background(), &Section{
		Endpoint:       "http://127.0.0.1:4318",
		ServiceName:    "orders",
		ServiceVersion: "1.2.3",
		SampleRatio:    1,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if tel.cfg.ServiceName != "orders" || tel.cfg.ServiceVersion != "1.2.3" {
		t.Fatalf("cfg = %+v", tel.cfg)
	}
	_, span := tel.Tracer().Start(context.Background(), "probe")
	if !span.IsRecording() {
		t.Fatal("endpoint is set: tracer must record spans")
	}
	// Span намеренно не завершается: экспортёр батчевый, а сеть в тестах
	// не нужна — незавершённые spans не экспортируются.
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestNewRejectsInvalidEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"grpc://collector:4317",
		"http://",
		"localhost:4318/v1/traces",
	} {
		tel, err := New(context.Background(), &Section{Endpoint: endpoint})
		if err == nil {
			_ = tel.Shutdown(context.Background())
			t.Fatalf("endpoint %q: want error", endpoint)
		}
		if tel != nil {
			t.Fatalf("endpoint %q: telemetry must be nil on error", endpoint)
		}
	}
}

func TestExporterOptions(t *testing.T) {
	cases := []struct {
		endpoint string
		wantErr  bool
	}{
		{"localhost:4318", false},
		{"localhost:4318/", false},
		{"http://localhost:4318", false},
		{"http://localhost:4318/", false},
		{"https://collector.example/v1/traces", false},
		{"", true},
		{"grpc://collector:4317", true},
		{"http://", true},
		{"localhost:4318/v1/traces", true},
	}
	for _, tc := range cases {
		opts, err := exporterOptions(Section{Endpoint: tc.endpoint, Insecure: true})
		if tc.wantErr {
			if err == nil {
				t.Fatalf("endpoint %q: want error", tc.endpoint)
			}
			continue
		}
		if err != nil {
			t.Fatalf("endpoint %q: %v", tc.endpoint, err)
		}
		if len(opts) == 0 {
			t.Fatalf("endpoint %q: no options", tc.endpoint)
		}
	}
}

func TestSamplerRespectsRatio(t *testing.T) {
	for _, tc := range []struct {
		ratio float64
		want  int
	}{
		{0, 0},
		{1, 1},
	} {
		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(
			sdktrace.WithSyncer(exp),
			sdktrace.WithSampler(samplerFor(tc.ratio)),
		)
		_, span := tp.Tracer(tracerName).Start(context.Background(), "root")
		span.End()
		if got := len(getSpans(exp)); got != tc.want {
			t.Fatalf("ratio %v: exported %d spans, want %d", tc.ratio, got, tc.want)
		}
		_ = tp.Shutdown(context.Background())
	}
}

// TestSamplerFollowsParent проверяет ParentBased: решение входящего
// traceparent важнее локальной доли сэмплирования.
func TestSamplerFollowsParent(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(exp),
		sdktrace.WithSampler(samplerFor(0)),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx := trace.ContextWithRemoteSpanContext(context.Background(), testSpanContext(t))
	_, span := tp.Tracer(tracerName).Start(ctx, "child")
	if !span.IsRecording() {
		t.Fatal("sampled parent must keep the child sampled even at ratio 0")
	}
	span.End()
	if got := len(getSpans(exp)); got != 1 {
		t.Fatalf("exported %d spans, want 1", got)
	}
}

func TestNewInstallsGlobalPropagators(t *testing.T) {
	prev := otelapi.GetTextMapPropagator()
	t.Cleanup(func() { otelapi.SetTextMapPropagator(prev) })

	if _, err := New(context.Background(), &Section{}); err != nil {
		t.Fatalf("New: %v", err)
	}

	header := http.Header{}
	ctx := trace.ContextWithSpanContext(context.Background(), testSpanContext(t))
	otelapi.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(header))
	if header.Get("traceparent") == "" {
		t.Fatalf("traceparent not injected: %v", header)
	}
}

func TestShutdownIdempotent(t *testing.T) {
	tel, _ := newTestTelemetry(t)
	for i := range 2 {
		if err := tel.Shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown #%d: %v", i+1, err)
		}
	}

	var nilTelemetry *Telemetry
	if err := nilTelemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("nil shutdown: %v", err)
	}
}

func TestEnableIdempotent(t *testing.T) {
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	flecta.ResetRegistry()
	t.Cleanup(flecta.ResetRegistry)

	Enable()
	Enable()

	app := flecta.New(flecta.WithLogger(slog.New(slog.DiscardHandler)))
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	tel, err := app.Container().Resolve[*Telemetry]()
	if err != nil {
		t.Fatalf("resolve *Telemetry: %v", err)
	}
	if tel == nil {
		t.Fatal("resolved nil *Telemetry")
	}
	if tel.cfg.Endpoint != "" {
		t.Fatalf("endpoint = %q, want empty", tel.cfg.Endpoint)
	}
	// Значения из default-тегов секции: сборка не требует конфиг-файла.
	if tel.cfg.ServiceName != defaultServiceName || !tel.cfg.Insecure || tel.cfg.SampleRatio != 1 {
		t.Fatalf("cfg = %+v", tel.cfg)
	}

	_, span := tel.Tracer().Start(context.Background(), "probe")
	if span.IsRecording() {
		t.Fatal("без endpoint сборка должна давать no-op трейсер")
	}
	span.End()

	if err := app.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
}
