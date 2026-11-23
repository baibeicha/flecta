package audit

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/web"
)

// newAuditRequest создаёт запрос с секретами в теле, заголовках и query:
// ни один из них не должен попасть в событие аудита.
func newAuditRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	body := strings.NewReader(`{"password":"hunter2","card":"4111-1111-1111-1111"}`)
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Cookie", "session=top-secret-cookie")
	req.Header.Set("X-Api-Key", "secret-api-key")
	req.RemoteAddr = "198.51.100.9:5555"
	return req.WithContext(web.WithRequestID(req.Context(), "req-42"))
}

// runAuditMiddleware прогоняет запрос через middleware и хендлер с заданным
// статусом.
func runAuditMiddleware(t *testing.T, mw web.Middleware, method, target string, status int) *httptest.ResponseRecorder {
	t.Helper()
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newAuditRequest(t, method, target))
	return rec
}

func TestMiddlewareFieldsAndResults(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   string
	}{
		{"ok", http.StatusOK, ResultSuccess},
		{"created", http.StatusCreated, ResultSuccess},
		{"redirect", http.StatusFound, ResultSuccess},
		{"unauthorized", http.StatusUnauthorized, ResultDenied},
		{"forbidden", http.StatusForbidden, ResultDenied},
		{"bad request", http.StatusBadRequest, ResultError},
		{"not found", http.StatusNotFound, ResultError},
		{"conflict", http.StatusConflict, ResultError},
		{"too many requests", http.StatusTooManyRequests, ResultError},
		{"internal", http.StatusInternalServerError, ResultError},
		{"unavailable", http.StatusServiceUnavailable, ResultError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &captureSink{}
			logger := New(sink, WithClock(func() time.Time { return testTime }))
			rec := runAuditMiddleware(t, logger.Middleware(), http.MethodGet,
				"/orders/42?token=super-secret", tc.status)

			if rec.Code != tc.status {
				t.Fatalf("response status = %d, want %d", rec.Code, tc.status)
			}
			if sink.len() != 1 {
				t.Fatalf("events = %d, want 1", sink.len())
			}

			ev := sink.last()
			if ev.Action != DefaultAction {
				t.Fatalf("action = %q, want %q", ev.Action, DefaultAction)
			}
			if ev.Resource != "/orders/42" {
				t.Fatalf("resource = %q, want path without query", ev.Resource)
			}
			if ev.Result != tc.want {
				t.Fatalf("result = %q, want %q", ev.Result, tc.want)
			}
			if ev.RequestID != "req-42" {
				t.Fatalf("request id = %q, want req-42", ev.RequestID)
			}
			if ev.IP != "198.51.100.9" {
				t.Fatalf("ip = %q, want 198.51.100.9", ev.IP)
			}
			if ev.Actor != "" {
				t.Fatalf("actor = %q, want empty without WithActor", ev.Actor)
			}
			if !ev.Time.Equal(testTime) {
				t.Fatalf("time = %v, want %v", ev.Time, testTime)
			}
			if got := ev.Metadata["method"]; got != http.MethodGet {
				t.Fatalf("metadata method = %q", got)
			}
			if got := ev.Metadata["status"]; got != strconv.Itoa(tc.status) {
				t.Fatalf("metadata status = %q, want %d", got, tc.status)
			}

			// Событие не должно содержать тела, заголовков и query.
			body, err := jsonv2.Marshal(ev)
			if err != nil {
				t.Fatalf("marshal event: %v", err)
			}
			for _, secret := range []string{
				"hunter2", "4111", "super-secret", "secret-api-key",
				"top-secret-cookie", "password", "Authorization", "Cookie",
			} {
				if strings.Contains(string(body), secret) {
					t.Fatalf("secret %q leaked into event: %s", secret, body)
				}
			}
		})
	}
}

func TestMiddlewareImplicitOK(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink)
	mw := logger.Middleware()
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newAuditRequest(t, http.MethodGet, "/ping"))

	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	ev := sink.last()
	if ev.Result != ResultSuccess || ev.Metadata["status"] != "200" {
		t.Fatalf("event = %+v", ev)
	}
}

func TestMiddlewareSkipPaths(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink)
	mw := logger.Middleware(
		WithSkipPaths("/health"),
		WithSkipPaths(" ", "/metrics"),
	)

	for _, path := range []string{"/health", "/metrics"} {
		rec := runAuditMiddleware(t, mw, http.MethodGet, path, http.StatusOK)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", path, rec.Code)
		}
	}
	if got := sink.len(); got != 0 {
		t.Fatalf("skipped paths produced %d events", got)
	}

	// Совпадение точное: /metrics/extra не пропускается.
	runAuditMiddleware(t, mw, http.MethodGet, "/metrics/extra", http.StatusOK)
	runAuditMiddleware(t, mw, http.MethodPost, "/orders", http.StatusCreated)

	events := sink.got()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Resource != "/metrics/extra" || events[1].Resource != "/orders" {
		t.Fatalf("resources = %q, %q", events[0].Resource, events[1].Resource)
	}
}

func TestMiddlewareAuditActions(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink)
	mw := logger.Middleware(WithAuditActions("http.request", " admin.read "))

	runAuditMiddleware(t, mw, http.MethodGet, "/admin/users", http.StatusOK)

	events := sink.got()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (one per action)", len(events))
	}
	if events[0].Action != "http.request" || events[1].Action != "admin.read" {
		t.Fatalf("actions = %q, %q", events[0].Action, events[1].Action)
	}
	if events[0].Resource != "/admin/users" || events[1].Resource != "/admin/users" {
		t.Fatalf("resources = %q, %q", events[0].Resource, events[1].Resource)
	}
}

func TestMiddlewareAuditActionsDefault(t *testing.T) {
	sink := &captureSink{}
	mw := New(sink).Middleware(WithAuditActions("", "   "))

	runAuditMiddleware(t, mw, http.MethodGet, "/x", http.StatusOK)

	events := sink.got()
	if len(events) != 1 || events[0].Action != DefaultAction {
		t.Fatalf("events = %+v, want single default action", events)
	}
}

func TestMiddlewareNilLogger(t *testing.T) {
	var logger *Logger
	mw := logger.Middleware()
	if mw == nil {
		t.Fatal("nil logger returned nil middleware")
	}

	rec := runAuditMiddleware(t, mw, http.MethodGet, "/x", http.StatusCreated)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
}

func TestMiddlewareSinkErrorDoesNotBreakRequest(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	sink := &captureSink{err: errors.New("storage down")}
	logger := New(sink)
	mw := logger.Middleware()
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newAuditRequest(t, http.MethodGet, "/orders"))

	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("response = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
	if sink.len() != 1 {
		t.Fatalf("sink calls = %d, want 1", sink.len())
	}
	out := buf.String()
	for _, want := range []string{"audit: event was not written", "storage down", "action=http.request"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log %q does not contain %q", out, want)
		}
	}
}

func TestMiddlewarePanicLoggedAndRethrown(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink)
	handler := logger.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), newAuditRequest(t, http.MethodGet, "/panic"))
	}()

	if recovered != "boom" {
		t.Fatalf("recovered = %v, want middleware to rethrow the panic", recovered)
	}
	if sink.len() != 1 {
		t.Fatalf("events = %d, want 1", sink.len())
	}
	ev := sink.last()
	if ev.Result != ResultError {
		t.Fatalf("result = %q, want %q", ev.Result, ResultError)
	}
	if ev.Metadata["status"] != "500" {
		t.Fatalf("status metadata = %q, want 500", ev.Metadata["status"])
	}
}

func TestMiddlewareConcurrent(t *testing.T) {
	const n = 20
	sink := &captureSink{}
	mw := New(sink).Middleware()

	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runAuditMiddleware(t, mw, http.MethodGet, "/orders", http.StatusOK)
		}()
	}
	wg.Wait()

	if got := sink.len(); got != n {
		t.Fatalf("events = %d, want %d", got, n)
	}
}
