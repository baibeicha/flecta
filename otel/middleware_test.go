package otel

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta/web"
)

// newTestRouter собирает роутер с middleware трейсинга и одним GET-маршрутом.
func newTestRouter(t *testing.T, tel *Telemetry, pattern string, h http.Handler) *web.Router {
	t.Helper()
	r := web.NewRouter()
	if tel != nil {
		r.Use(tel.Middleware())
	}
	r.GET(pattern, web.Raw(h))
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	return r
}

// serve прогоняет запрос через handler и возвращает recorder.
func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMiddlewareServerSpan(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	})
	r := newTestRouter(t, tel, "/users/{id}", h)

	rec := serve(r, httptest.NewRequest(http.MethodGet, "/users/42", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != "GET /users/{id}" {
		t.Fatalf("span name = %q, want %q", sp.Name(), "GET /users/{id}")
	}
	if sp.SpanKind() != trace.SpanKindServer {
		t.Fatalf("span kind = %v, want server", sp.SpanKind())
	}
	requireStringAttr(t, sp, attrHTTPMethod, http.MethodGet)
	requireStringAttr(t, sp, attrHTTPRoute, "/users/{id}")
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusCreated)
	if _, ok := spanAttr(sp, attrHTTPTarget); ok {
		t.Fatal("http.target must be set only when the route is unknown")
	}
	if sp.Status().Code != codes.Unset {
		t.Fatalf("status = %v, want unset", sp.Status().Code)
	}
}

func TestMiddlewareContinuesRemoteTrace(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	r := newTestRouter(t, tel, "/orders", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if rec := serve(r, req); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if got := sp.Parent().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("parent trace id = %s", got)
	}
	if got := sp.Parent().SpanID().String(); got != "00f067aa0ba902b7" {
		t.Fatalf("parent span id = %s", got)
	}
	if got := sp.SpanContext().TraceID(); got != sp.Parent().TraceID() {
		t.Fatalf("span trace id = %s, want continuation of %s", got, sp.Parent().TraceID())
	}
	if !sp.SpanContext().IsSampled() {
		t.Fatal("sampled parent must keep the span sampled")
	}
}

func TestMiddlewareServerError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	r := newTestRouter(t, tel, "/boom", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	serve(r, httptest.NewRequest(http.MethodGet, "/boom", nil))

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusServiceUnavailable)
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error (5xx)", sp.Status().Code)
	}
	if sp.Status().Description != "HTTP 503" {
		t.Fatalf("status description = %q", sp.Status().Description)
	}
}

func TestMiddlewareRecordsPanic(t *testing.T) {
	// web.Recover логирует панику в slog — в тесте это шум.
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	tel, exp := newTestTelemetry(t)
	r := newTestRouter(t, tel, "/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("kaboom")
	}))

	// Панику превращает в 500 внешний middleware — как в web.Server.
	rec := serve(web.Recover()(r), httptest.NewRequest(http.MethodGet, "/panic", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusInternalServerError)
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error", sp.Status().Code)
	}
	if msg := exceptionMessage(sp); msg != "web: panic: kaboom" {
		t.Fatalf("exception.message = %q", msg)
	}
}

func TestMiddlewareUnknownRouteFallsBackToTarget(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	r := newTestRouter(t, tel, "/known", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	if rec := serve(r, httptest.NewRequest(http.MethodGet, "/missing?q=1", nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != http.MethodGet {
		t.Fatalf("span name = %q, want %q", sp.Name(), http.MethodGet)
	}
	if _, ok := spanAttr(sp, attrHTTPRoute); ok {
		t.Fatal("http.route must be absent for 404")
	}
	requireStringAttr(t, sp, attrHTTPTarget, "/missing?q=1")
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusNotFound)
	if sp.Status().Code != codes.Unset {
		t.Fatalf("4xx must not set Error status, got %v", sp.Status().Code)
	}
}

func TestMiddlewareNilTelemetry(t *testing.T) {
	var tel *Telemetry
	mw := tel.Middleware()
	if mw == nil {
		t.Fatal("nil telemetry must return a pass-through middleware")
	}
	r := newTestRouter(t, nil, "/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := serve(mw(r), httptest.NewRequest(http.MethodGet, "/ping", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tel.MiddlewarePriority() != 15 {
		t.Fatalf("priority = %d, want 15", tel.MiddlewarePriority())
	}
}

func TestMiddlewareContextPropagation(t *testing.T) {
	// Span должен видеть traceparent из контекста, даже если заголовков нет:
	// так работает вложенность с внешними инструментами.
	tel, exp := newTestTelemetry(t)
	var handlerCtx context.Context
	r := newTestRouter(t, tel, "/ctx", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handlerCtx = req.Context()
	}))

	parent := testSpanContext(t)
	ctx := trace.ContextWithSpanContext(context.Background(), parent)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/ctx", nil)
	serve(r, req)

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	if spans[0].Parent().SpanID() != parent.SpanID() {
		t.Fatalf("parent span id = %s, want %s", spans[0].Parent().SpanID(), parent.SpanID())
	}
	if sc := trace.SpanContextFromContext(handlerCtx); !sc.IsValid() {
		t.Fatal("handler context must carry the server span")
	}
}
