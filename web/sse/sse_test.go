package sse_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/sse"
)

func TestStream(t *testing.T) {
	r := web.NewRouter()
	r.GET("/events", func(ctx context.Context) error {
		return sse.Stream(ctx, func(ctx context.Context, w *sse.Writer) error {
			if err := w.Send(sse.Event{ID: "1", Name: "tick", Data: []byte("hello")}); err != nil {
				return err
			}
			return w.SendJSON("user", map[string]string{"name": "Ann"})
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))

	if rec.Code != 200 {
		t.Fatalf("status: %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type: %q", ct)
	}
	out := rec.Body.String()
	for _, want := range []string{"id: 1", "event: tick", "data: hello", "event: user", `"name":"Ann"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestStreamErrorAfterHeaders(t *testing.T) {
	r := web.NewRouter()
	r.GET("/events", func(ctx context.Context) error {
		return sse.Stream(ctx, func(ctx context.Context, w *sse.Writer) error {
			if err := w.Send(sse.Event{Data: []byte("x")}); err != nil {
				return err
			}
			return context.Canceled
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))
	if rec.Code != 200 {
		t.Fatalf("headers must stay 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("error body must not be appended: %s", rec.Body.String())
	}
}

func TestSendRejectsInvalidFields(t *testing.T) {
	tests := []struct {
		name string
		ev   sse.Event
	}{
		{name: "id LF", ev: sse.Event{ID: "1\nevent: injected"}},
		{name: "id CR", ev: sse.Event{ID: "1\r"}},
		{name: "id too long", ev: sse.Event{ID: strings.Repeat("a", sse.MaxEventIDLen+1)}},
		{name: "name LF", ev: sse.Event{Name: "tick\ndata: injected"}},
		{name: "name CR", ev: sse.Event{Name: "tick\r"}},
		{name: "name too long", ev: sse.Event{Name: strings.Repeat("a", sse.MaxEventNameLen+1)}},
		{name: "data too large", ev: sse.Event{Data: make([]byte, sse.MaxEventDataLen+1)}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var sendErr error
			r := web.NewRouter()
			r.GET("/events", func(ctx context.Context) error {
				return sse.Stream(ctx, func(_ context.Context, w *sse.Writer) error {
					sendErr = w.Send(tc.ev)
					return nil
				})
			})
			if err := r.FreezeDefault(); err != nil {
				t.Fatal(err)
			}

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))

			if !errors.Is(sendErr, sse.ErrInvalidEvent) {
				t.Fatalf("Send error = %v, want ErrInvalidEvent", sendErr)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("invalid event was written: %q", rec.Body.String())
			}
		})
	}
}

func TestSendNormalizesDataNewlines(t *testing.T) {
	var sendErr error
	r := web.NewRouter()
	r.GET("/events", func(ctx context.Context) error {
		return sse.Stream(ctx, func(_ context.Context, w *sse.Writer) error {
			sendErr = w.Send(sse.Event{ID: "1", Name: "tick", Data: []byte("a\r\nb\rc\nd")})
			return nil
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))
	if sendErr != nil {
		t.Fatalf("Send: %v", sendErr)
	}
	out := rec.Body.String()
	if strings.Contains(out, "\r") {
		t.Fatalf("response contains CR: %q", out)
	}
	for _, want := range []string{"data: a\n", "data: b\n", "data: c\n", "data: d\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
}

func TestSendAcceptsFieldLimits(t *testing.T) {
	var sendErr error
	r := web.NewRouter()
	r.GET("/events", func(ctx context.Context) error {
		return sse.Stream(ctx, func(_ context.Context, w *sse.Writer) error {
			sendErr = w.Send(sse.Event{
				ID:   strings.Repeat("a", sse.MaxEventIDLen),
				Name: strings.Repeat("b", sse.MaxEventNameLen),
				Data: []byte("ok"),
			})
			return nil
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))
	if sendErr != nil {
		t.Fatalf("Send at limits: %v", sendErr)
	}
	if !strings.Contains(rec.Body.String(), "data: ok\n") {
		t.Fatalf("event missing: %q", rec.Body.String())
	}
}

func TestHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := web.NewRouter()
		r.GET("/events", func(ctx context.Context) error {
			return sse.Stream(ctx, func(ctx context.Context, w *sse.Writer) error {
				<-time.After(25 * time.Millisecond)
				return nil
			}, sse.WithHeartbeat(10*time.Millisecond))
		})
		if err := r.FreezeDefault(); err != nil {
			t.Fatal(err)
		}

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/events", nil))
		if !strings.Contains(rec.Body.String(), ": ping") {
			t.Fatalf("no heartbeat: %q", rec.Body.String())
		}
	})
}
