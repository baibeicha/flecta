package otel

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/httpc"
)

// keepExporter — InMemoryExporter, переживающий Shutdown провайдера:
// tracetest.InMemoryExporter.Shutdown очищает накопленные spans, а тесту нужно
// прочитать их после Shutdown (он дописывает очередь батчей).
type keepExporter struct {
	*tracetest.InMemoryExporter
}

// Shutdown не очищает накопленные spans.
func (keepExporter) Shutdown(context.Context) error { return nil }

// useInMemoryExporter подменяет OTLP/HTTP-экспортёр in-memory: New собирает
// батчевый provider, поэтому spans появляются после Shutdown (он дописывает
// очередь батчей).
func useInMemoryExporter(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	prev := newSpanExporter
	newSpanExporter = func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return keepExporter{InMemoryExporter: exp}, nil
	}
	t.Cleanup(func() { newSpanExporter = prev })
	return exp
}

// newAutoTelemetry создаёт *Telemetry с непустым Endpoint и in-memory
// экспортёром; auto управляет автоинструментацией.
func newAutoTelemetry(t *testing.T, auto bool) (*Telemetry, *tracetest.InMemoryExporter) {
	t.Helper()
	exp := useInMemoryExporter(t)

	var opts []Option
	if !auto {
		opts = append(opts, WithAutoInstrument(false))
	}
	tel, err := New(context.Background(), &Section{
		Endpoint:    "http://127.0.0.1:4318",
		ServiceName: "auto",
		SampleRatio: 1,
	}, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	return tel, exp
}

// flushSpans останавливает provider и возвращает экспортированные spans.
func flushSpans(t *testing.T, tel *Telemetry, exp *tracetest.InMemoryExporter) []sdktrace.ReadOnlySpan {
	t.Helper()
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	return getSpans(exp)
}

// ─── fake SQL-драйвер: db.DB без настоящей базы ───────────────────────────

// fakeDBDriver — минимальный database/sql-драйвер, который ничего не делает,
// но позволяет пройти через db.DB и получить событие db.Observer.
type fakeDBDriver struct{}

func (fakeDBDriver) Open(string) (driver.Conn, error) { return fakeDBConn{}, nil }

type fakeDBConn struct{}

func (fakeDBConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("oteltest: prepare is not supported")
}

func (fakeDBConn) Close() error { return nil }

func (fakeDBConn) Begin() (driver.Tx, error) {
	return nil, errors.New("oteltest: transactions are not supported")
}

func (fakeDBConn) Ping(context.Context) error { return nil }

func (fakeDBConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

// fakeDBConnector отдаёт соединения fakeDBDriver.
type fakeDBConnector struct{}

func (fakeDBConnector) Connect(context.Context) (driver.Conn, error) { return fakeDBConn{}, nil }

func (fakeDBConnector) Driver() driver.Driver { return fakeDBDriver{} }

// openFakeDB открывает db.DB поверх fake-драйвера.
func openFakeDB(t *testing.T) *db.DB {
	t.Helper()
	db.Register("oteltest", func(context.Context, *db.Connection) (*sql.DB, db.Dialect, error) {
		return sql.OpenDB(fakeDBConnector{}), db.QuestionDialect("oteltest", false, false), nil
	})
	d, err := db.Open(context.Background(), &db.Section{Driver: "oteltest", DSN: "fake"}, nil)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// emitEvents прогоняет по одному событию DB, кэша и HTTP-клиента через
// штатные пути уведомления наблюдателей.
func emitEvents(t *testing.T) {
	t.Helper()
	ctx := context.Background()

	if _, err := openFakeDB(t).Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("db.Exec: %v", err)
	}

	cache.Notify(ctx, cache.Event{
		Op:        "get",
		Namespace: "users",
		Key:       "users:1",
		Result:    "hit",
		Duration:  2 * time.Millisecond,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	manager, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
		"users": {BaseURL: srv.URL},
	}}, nil)
	if err != nil {
		t.Fatalf("httpc.NewManager: %v", err)
	}
	client, err := manager.Client("users")
	if err != nil {
		t.Fatalf("httpc client: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/users/1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, err := client.Do(ctx, req, nil); err != nil {
		t.Fatalf("client.Do: %v", err)
	}
}

// TestNewAutoInstruments проверяет, что New с непустым Endpoint сам подключает
// наблюдателей и события DB, кэша и HTTP-клиента становятся spans.
func TestNewAutoInstruments(t *testing.T) {
	tel, exp := newAutoTelemetry(t, true)

	emitEvents(t)

	spans := flushSpans(t, tel, exp)
	if len(spans) != 3 {
		t.Fatalf("exported %d spans, want 3: %s", len(spans), spanNames(spans))
	}

	byName := make(map[string]sdktrace.ReadOnlySpan, len(spans))
	for _, sp := range spans {
		byName[sp.Name()] = sp
		if sp.SpanKind() != trace.SpanKindClient {
			t.Fatalf("span %q kind = %v, want client", sp.Name(), sp.SpanKind())
		}
	}

	dbSpan, ok := byName["db.query"]
	if !ok {
		t.Fatalf("no db.query span: %s", spanNames(spans))
	}
	requireStringAttr(t, dbSpan, attrDBName, "default")
	requireStringAttr(t, dbSpan, attrDBOperation, "exec")

	cacheSpan, ok := byName["cache.get"]
	if !ok {
		t.Fatalf("no cache.get span: %s", spanNames(spans))
	}
	requireStringAttr(t, cacheSpan, attrCacheNamespace, "users")
	requireStringAttr(t, cacheSpan, attrCacheKey, "users:1")
	requireStringAttr(t, cacheSpan, attrCacheResult, "hit")

	httpSpan, ok := byName[http.MethodGet]
	if !ok {
		t.Fatalf("no GET span: %s", spanNames(spans))
	}
	requireStringAttr(t, httpSpan, attrHTTPMethod, http.MethodGet)
	requireIntAttr(t, httpSpan, attrHTTPStatusCode, http.StatusOK)
	url, ok := spanAttr(httpSpan, attrHTTPURL)
	if !ok || url.AsString() == "" {
		t.Fatalf("GET span: http.url missing: %v", httpSpan.Attributes())
	}
}

// TestNewAutoInstrumentDisabled проверяет, что WithAutoInstrument(false)
// отключает автоинструментацию: событий подсистем spans не создают.
func TestNewAutoInstrumentDisabled(t *testing.T) {
	tel, exp := newAutoTelemetry(t, false)

	if got := autoTelemetry(); got == tel {
		t.Fatal("New с WithAutoInstrument(false) не должен становиться получателем событий")
	}

	emitEvents(t)

	if spans := flushSpans(t, tel, exp); len(spans) != 0 {
		t.Fatalf("exported %d spans with auto-instrumentation off: %s", len(spans), spanNames(spans))
	}
}

// TestNewAutoInstrumentNoDuplicateSpans проверяет защиту от повторной
// регистрации: адаптеры регистрируются один раз, а получателем событий
// становится последний *Telemetry — событие рождает ровно один span.
func TestNewAutoInstrumentNoDuplicateSpans(t *testing.T) {
	first, firstExp := newAutoTelemetry(t, true)
	second, secondExp := newAutoTelemetry(t, true)

	cache.Notify(context.Background(), cache.Event{
		Op:        "get",
		Namespace: "users",
		Key:       "users:2",
		Result:    "miss",
	})

	if got := len(flushSpans(t, second, secondExp)); got != 1 {
		t.Fatalf("second exporter: %d spans, want 1", got)
	}
	if got := len(getSpans(firstExp)); got != 0 {
		t.Fatalf("first exporter: %d spans, want 0 (duplicate registration)", got)
	}
	if err := first.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown first: %v", err)
	}
}

// TestHTTPClientObserverError проверяет статус Error и маскирование пароля.
func TestHTTPClientObserverError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.HTTPClientObserver().Observe(context.Background(), httpc.Event{
		Client:   "users",
		Method:   http.MethodPost,
		URL:      "https://user:secret@api.example.com/users",
		Status:   http.StatusInternalServerError,
		Duration: 3 * time.Millisecond,
		Err:      errors.New("boom"),
	})

	sp := getSpans(exp)[0]
	if sp.Name() != http.MethodPost {
		t.Fatalf("span name = %q, want %q", sp.Name(), http.MethodPost)
	}
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error", sp.Status().Code)
	}
	requireStringAttr(t, sp, attrHTTPURL, "https://user:xxxxx@api.example.com/users")
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusInternalServerError)
	if msg := exceptionMessage(sp); msg != "boom" {
		t.Fatalf("exception.message = %q, want %q", msg, "boom")
	}
}

// TestHTTPClientObserverDefaults проверяет span без метода и ошибки.
func TestHTTPClientObserverDefaults(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.HTTPClientObserver().Observe(context.Background(), httpc.Event{})

	sp := getSpans(exp)[0]
	if sp.Name() != spanHTTPClient {
		t.Fatalf("span name = %q, want %q", sp.Name(), spanHTTPClient)
	}
	if _, ok := spanAttr(sp, attrHTTPMethod); ok {
		t.Fatal("empty method must not be recorded")
	}
	if _, ok := spanAttr(sp, attrHTTPStatusCode); ok {
		t.Fatal("zero status must not be recorded")
	}
}

// TestHTTPClientObserverNilTelemetry проверяет no-op поведение nil-получателя.
func TestHTTPClientObserverNilTelemetry(t *testing.T) {
	var tel *Telemetry
	tel.HTTPClientObserver().Observe(context.Background(), httpc.Event{Method: http.MethodGet})
}

// spanNames перечисляет имена spans для диагностики.
func spanNames(spans []sdktrace.ReadOnlySpan) string {
	names := make([]string, len(spans))
	for i, sp := range spans {
		names[i] = sp.Name()
	}
	return "[" + strings.Join(names, ", ") + "]"
}
