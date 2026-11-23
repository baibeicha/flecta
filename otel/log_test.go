package otel

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
)

// memoryLogExporter — in-memory sdklog.Exporter: записи доступны сразу, без
// сети и батчинга. logtest из sdk/log с версии 1.47 отдаёт только
// RecordFactory, поэтому экспортёр для тестов объявлен здесь.
type memoryLogExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
	err     error
}

// Export реализует sdklog.Exporter.
func (e *memoryLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	for i := range records {
		e.records = append(e.records, records[i].Clone())
	}
	return nil
}

// Shutdown реализует sdklog.Exporter.
func (e *memoryLogExporter) Shutdown(context.Context) error { return nil }

// ForceFlush реализует sdklog.Exporter.
func (e *memoryLogExporter) ForceFlush(context.Context) error { return nil }

// Records возвращает копию накопленных записей.
func (e *memoryLogExporter) Records() []sdklog.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]sdklog.Record(nil), e.records...)
}

// Reset очищает накопленные записи.
func (e *memoryLogExporter) Reset() {
	e.mu.Lock()
	e.records = nil
	e.mu.Unlock()
}

// newLogTestTelemetry собирает Telemetry поверх in-memory экспортёра логов.
func newLogTestTelemetry(t *testing.T, exp *memoryLogExporter) *Telemetry {
	t.Helper()
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })
	return &Telemetry{
		cfg:          Section{ServiceName: "test", Logs: true},
		logger:       lp.Logger(loggerName),
		shutdownLogs: lp.Shutdown,
	}
}

// capturedRecord — запись, увиденная next-обработчиком.
type capturedRecord struct {
	message string
	level   slog.Level
}

// logSink собирает записи, дошедшие до next.
type logSink struct {
	mu      sync.Mutex
	records []capturedRecord
}

// Messages возвращает сообщения дошедших записей.
func (s *logSink) Messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.records))
	for i, r := range s.records {
		out[i] = r.message
	}
	return out
}

// captureHandler — slog.Handler, который запоминает записи в общем logSink.
type captureHandler struct {
	sink   *logSink
	err    error
	attrs  []slog.Attr
	groups []string
}

// Enabled реализует slog.Handler.
func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

// Handle реализует slog.Handler: сохраняет запись и возвращает заданную
// ошибку.
func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.sink.mu.Lock()
	h.sink.records = append(h.sink.records, capturedRecord{message: r.Message, level: r.Level})
	h.sink.mu.Unlock()
	return h.err
}

// WithAttrs реализует slog.Handler.
func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &clone
}

// WithGroup реализует slog.Handler.
func (h *captureHandler) WithGroup(name string) slog.Handler {
	clone := *h
	clone.groups = append(append([]string(nil), h.groups...), name)
	return &clone
}

// recordAttrs переводит атрибуты записи в карту по ключу.
func recordAttrs(rec sdklog.Record) map[string]attribute.Value {
	out := make(map[string]attribute.Value, rec.AttributesLen())
	rec.WalkAttributes(func(kv attribute.KeyValue) bool {
		out[string(kv.Key)] = kv.Value
		return true
	})
	return out
}

// requireRecordAttr проверяет строковый атрибут записи.
func requireRecordAttr(t *testing.T, attrs map[string]attribute.Value, key, want string) {
	t.Helper()
	v, ok := attrs[key]
	if !ok {
		t.Fatalf("attribute %q missing; attrs=%v", key, attrs)
	}
	if got := v.AsString(); got != want {
		t.Fatalf("attribute %q = %q, want %q", key, got, want)
	}
}

// onlyRecord требует ровно одну экспортированную запись.
func onlyRecord(t *testing.T, exp *memoryLogExporter) sdklog.Record {
	t.Helper()
	records := exp.Records()
	if len(records) != 1 {
		t.Fatalf("exported %d records, want 1", len(records))
	}
	return records[0]
}

func TestLogHandlerWritesToNextAndExports(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)
	sink := &logSink{}

	logger := slog.New(tel.LogHandler(&captureHandler{sink: sink})).
		With("service", "orders").
		WithGroup("http")
	logger.Info("request handled", "method", "GET", "status", 200)

	if got := sink.Messages(); len(got) != 1 || got[0] != "request handled" {
		t.Fatalf("next got %v, want one record", got)
	}

	rec := onlyRecord(t, exp)
	if got := rec.Body().AsString(); got != "request handled" {
		t.Fatalf("body = %q", got)
	}
	if rec.Severity() != otellog.SeverityInfo {
		t.Fatalf("severity = %v, want INFO", rec.Severity())
	}
	if rec.SeverityText() != "INFO" {
		t.Fatalf("severity text = %q, want INFO", rec.SeverityText())
	}
	if rec.Timestamp().IsZero() {
		t.Fatal("timestamp is zero")
	}

	attrs := recordAttrs(rec)
	requireRecordAttr(t, attrs, "level", "INFO")
	requireRecordAttr(t, attrs, "message", "request handled")
	requireRecordAttr(t, attrs, "service", "orders")
	requireRecordAttr(t, attrs, "http.method", "GET")
	if got, ok := attrs["http.status"]; !ok || got.AsInt64() != 200 {
		t.Fatalf("http.status = %v (ok=%v), want 200", got, ok)
	}
}

func TestLogHandlerWithoutNext(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)

	handler := tel.LogHandler(nil)
	if !handler.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("export is on: Enabled must be true without next")
	}

	slog.New(handler).Warn("no next", "code", 7)

	rec := onlyRecord(t, exp)
	if rec.Body().AsString() != "no next" {
		t.Fatalf("body = %q", rec.Body().AsString())
	}
	if rec.Severity() != otellog.SeverityWarn {
		t.Fatalf("severity = %v, want WARN", rec.Severity())
	}
	if got := recordAttrs(rec)["code"]; got.AsInt64() != 7 {
		t.Fatalf("code = %v, want 7", got)
	}
}

// TestLogHandlerEmptyEndpointIsPassthrough проверяет no-op экспорт без
// Endpoint: запись доходит до next, но никуда не экспортируется.
func TestLogHandlerEmptyEndpointIsPassthrough(t *testing.T) {
	tel, err := New(context.Background(), &Section{Logs: true}, WithAutoInstrument(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if tel.logger != nil || tel.shutdownLogs != nil {
		t.Fatal("empty endpoint must not create a logger provider")
	}

	sink := &logSink{}
	logger := slog.New(tel.LogHandler(&captureHandler{sink: sink}))
	logger.Info("local only")
	if got := sink.Messages(); len(got) != 1 || got[0] != "local only" {
		t.Fatalf("next got %v", got)
	}

	if tel.LogHandler(nil).Enabled(context.Background(), slog.LevelInfo) {
		// next == nil и экспорт выключен: handler не должен включаться.
		t.Fatal("Enabled must be false without next and export")
	}
}

// TestLogHandlerNilTelemetry проверяет, что nil-получатель безопасен.
func TestLogHandlerNilTelemetry(t *testing.T) {
	var tel *Telemetry

	sink := &logSink{}
	logger := slog.New(tel.LogHandler(&captureHandler{sink: sink}))
	logger.Info("still works")
	if got := sink.Messages(); len(got) != 1 || got[0] != "still works" {
		t.Fatalf("next got %v", got)
	}

	handler := tel.LogHandler(nil)
	if handler.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("nil telemetry without next must be disabled")
	}
	if err := handler.Handle(context.Background(), slog.NewRecord(time.Now(), slog.LevelInfo, "x", 0)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
}

// TestLogHandlerTraceCorrelation проверяет trace_id/span_id из контекста.
func TestLogHandlerTraceCorrelation(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)

	ctx := trace.ContextWithSpanContext(context.Background(), testSpanContext(t))
	slog.New(tel.LogHandler(nil)).InfoContext(ctx, "in span")

	attrs := recordAttrs(onlyRecord(t, exp))
	requireRecordAttr(t, attrs, "trace_id", "4bf92f3577b34da6a3ce929d0e0e4736")
	requireRecordAttr(t, attrs, "span_id", "00f067aa0ba902b7")

	// Без span'а атрибутов корреляции нет.
	exp.Reset()
	slog.New(tel.LogHandler(nil)).Info("without span")
	attrs = recordAttrs(onlyRecord(t, exp))
	if _, ok := attrs["trace_id"]; ok {
		t.Fatalf("trace_id must be omitted outside a span: %v", attrs)
	}
	if _, ok := attrs["span_id"]; ok {
		t.Fatalf("span_id must be omitted outside a span: %v", attrs)
	}
}

func TestLogHandlerSeverityMapping(t *testing.T) {
	cases := []struct {
		level slog.Level
		want  otellog.Severity
		text  string
	}{
		{slog.LevelDebug, otellog.SeverityDebug, "DEBUG"},
		{slog.LevelInfo, otellog.SeverityInfo, "INFO"},
		{slog.LevelWarn, otellog.SeverityWarn, "WARN"},
		{slog.LevelError, otellog.SeverityError, "ERROR"},
		{slog.LevelInfo + 2, otellog.SeverityInfo, "INFO+2"},
		{slog.LevelError + 4, otellog.SeverityError, "ERROR+4"},
	}
	for _, tc := range cases {
		exp := &memoryLogExporter{}
		tel := newLogTestTelemetry(t, exp)
		slog.New(tel.LogHandler(nil)).Log(context.Background(), tc.level, "level probe")

		rec := onlyRecord(t, exp)
		if rec.Severity() != tc.want {
			t.Fatalf("level %v: severity = %v, want %v", tc.level, rec.Severity(), tc.want)
		}
		if rec.SeverityText() != tc.text {
			t.Fatalf("level %v: severity text = %q, want %q", tc.level, rec.SeverityText(), tc.text)
		}
	}
}

// TestLogHandlerGroups проверяет разворачивание вложенных групп и порядок
// With/WithGroup: атрибуты, добавленные до группы, префикс не получают.
func TestLogHandlerGroups(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)

	logger := slog.New(tel.LogHandler(nil)).
		With("top", 1).
		WithGroup("g").
		With("inner", 2).
		WithGroup("deep")
	logger.Info("grouped",
		slog.Group("req", "id", 7, slog.Group("nested", "ok", true)),
		"leaf", 3.5,
	)

	attrs := recordAttrs(onlyRecord(t, exp))
	if got := attrs["top"]; got.AsInt64() != 1 {
		t.Fatalf("top = %v, want 1", got)
	}
	// Атрибут до WithGroup не должен получить префикс.
	if _, ok := attrs["g.top"]; ok {
		t.Fatalf("attr added before WithGroup was prefixed: %v", attrs)
	}
	if got := attrs["g.inner"]; got.AsInt64() != 2 {
		t.Fatalf("g.inner = %v, want 2", got)
	}
	if got := attrs["g.deep.leaf"]; got.AsFloat64() != 3.5 {
		t.Fatalf("g.deep.leaf = %v, want 3.5", got)
	}
	if got := attrs["g.deep.req.id"]; got.AsInt64() != 7 {
		t.Fatalf("g.deep.req.id = %v, want 7", got)
	}
	if got := attrs["g.deep.req.nested.ok"]; !got.AsBool() {
		t.Fatalf("g.deep.req.nested.ok = %v, want true", got)
	}
}

// TestLogHandlerAttrKinds проверяет перевод типов slog в атрибуты OTel.
func TestLogHandlerAttrKinds(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)

	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	big := uint64(1) << 63
	slog.New(tel.LogHandler(nil)).Info("kinds",
		"string", "s",
		"int", int64(-4),
		"uint", uint64(7),
		"big_uint", big,
		"float", 1.5,
		"bool", true,
		"duration", 1500*time.Millisecond,
		"time", when,
		"err", errors.New("boom"),
	)

	attrs := recordAttrs(onlyRecord(t, exp))
	requireRecordAttr(t, attrs, "string", "s")
	if got := attrs["int"]; got.AsInt64() != -4 {
		t.Fatalf("int = %v", got)
	}
	if got := attrs["uint"]; got.AsInt64() != 7 {
		t.Fatalf("uint = %v", got)
	}
	requireRecordAttr(t, attrs, "big_uint", "9223372036854775808")
	if got := attrs["float"]; got.AsFloat64() != 1.5 {
		t.Fatalf("float = %v", got)
	}
	if got := attrs["bool"]; !got.AsBool() {
		t.Fatalf("bool = %v", got)
	}
	requireRecordAttr(t, attrs, "duration", "1.5s")
	requireRecordAttr(t, attrs, "time", when.Format(time.RFC3339Nano))
	requireRecordAttr(t, attrs, "err", "boom")
}

// TestLogHandlerExportErrorDoesNotBreak проверяет, что ошибка экспортёра не
// ломает логирование: запись доходит до next, Handle возвращает nil.
func TestLogHandlerExportErrorDoesNotBreak(t *testing.T) {
	prev := otelapi.GetErrorHandler()
	otelapi.SetErrorHandler(otelapi.ErrorHandlerFunc(func(error) {}))
	t.Cleanup(func() { otelapi.SetErrorHandler(prev) })

	exp := &memoryLogExporter{err: errors.New("collector down")}
	tel := newLogTestTelemetry(t, exp)
	sink := &logSink{}
	handler := tel.LogHandler(&captureHandler{sink: sink})

	logger := slog.New(handler)
	// slog.Logger игнорирует ошибку Handle, поэтому проверяем её напрямую.
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "export fails", 0)
	if err := handler.Handle(context.Background(), record); err != nil {
		t.Fatalf("Handle = %v, want nil on export error", err)
	}
	logger.Info("still logged")
	if got := sink.Messages(); len(got) != 2 {
		t.Fatalf("next got %v, want 2 records", got)
	}
}

// TestLogHandlerNextError проверяет, что ошибка next возвращается, а экспорт
// всё равно выполняется.
func TestLogHandlerNextError(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)
	sink := &logSink{}
	want := errors.New("next failed")
	handler := tel.LogHandler(&captureHandler{sink: sink, err: want})

	err := handler.Handle(context.Background(), slog.NewRecord(time.Now(), slog.LevelInfo, "both", 0))
	if !errors.Is(err, want) {
		t.Fatalf("Handle = %v, want %v", err, want)
	}
	if got := sink.Messages(); len(got) != 1 {
		t.Fatalf("next got %v", got)
	}
	if len(exp.Records()) != 1 {
		t.Fatalf("exported %d records, want 1", len(exp.Records()))
	}
}

// TestLogHandlerWithGroupEmpty проверяет, что пустая группа возвращает тот же
// handler (slog считает это ошибкой вызывающего).
func TestLogHandlerWithGroupEmpty(t *testing.T) {
	exp := &memoryLogExporter{}
	tel := newLogTestTelemetry(t, exp)
	handler := tel.LogHandler(nil)

	if got := handler.WithGroup(""); got != handler {
		t.Fatal("WithGroup(\"\") must return the same handler")
	}
	if got := handler.WithAttrs(nil); got != handler {
		t.Fatal("WithAttrs(nil) must return the same handler")
	}
}
