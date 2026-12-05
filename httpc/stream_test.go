package httpc_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/httpc"
)

func TestNewClientAndDisableProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":42,"name":"direct"}`))
	}))
	defer srv.Close()

	// Point HTTP_PROXY to a dead port; DisableProxy=true must bypass it.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	c, err := httpc.NewClient(httpc.ClientConfig{
		BaseURL:      srv.URL,
		DisableProxy: true,
		Timeout:      2 * time.Second,
	}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	got, err := httpc.Get[user](context.Background(), c, "/ok")
	if err != nil {
		t.Fatalf("Get with DisableProxy: %v", err)
	}
	if got.ID != 42 || got.Name != "direct" {
		t.Fatalf("got %+v", got)
	}
}

func TestGetBytes(t *testing.T) {
	want := []byte{0x01, 0x02, 0x03, 'h', 'a', 'r'}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/export.har" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	c, err := httpc.NewClient(httpc.ClientConfig{BaseURL: srv.URL + "/api"}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	got, err := c.GetBytes(context.Background(), "/export.har")
	if err != nil {
		t.Fatalf("GetBytes: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("GetBytes = %v, want %v", got, want)
	}
}

func TestGetBytesHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusBadRequest)
	}))
	defer srv.Close()

	c, err := httpc.NewClient(httpc.ClientConfig{BaseURL: srv.URL}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	_, err = c.GetBytes(context.Background(), "/fail")
	var herr *httpc.Error
	if !errors.As(err, &herr) || herr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want *httpc.Error 400", err)
	}
}

func TestStreamSSEIgnoresRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q, want text/event-stream", r.Header.Get("Accept"))
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected http.Flusher")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ": heartbeat\n\n")
		flusher.Flush()
		time.Sleep(120 * time.Millisecond)
		_, _ = fmt.Fprint(w, "event: traffic\ndata: {\"id\":\"1\"}\n\n")
		flusher.Flush()
		time.Sleep(80 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: line1\ndata: line2\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	c, err := httpc.NewClient(httpc.ClientConfig{
		BaseURL: srv.URL,
		Timeout: 50 * time.Millisecond, // Shorter than stream duration!
	}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	type sseMsg struct {
		event string
		data  string
	}
	var got []sseMsg
	err = c.StreamSSE(context.Background(), "/stream", func(ev, data string) error {
		got = append(got, sseMsg{event: ev, data: data})
		return nil
	})
	if err != nil {
		t.Fatalf("StreamSSE: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(got), got)
	}
	if got[0].event != "traffic" || got[0].data != `{"id":"1"}` {
		t.Fatalf("event 0 = %+v", got[0])
	}
	if got[1].event != "" || got[1].data != "line1\nline2" {
		t.Fatalf("event 1 = %+v", got[1])
	}
}

func TestStreamSSECancelAndCallbackError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			if r.Context().Err() != nil {
				return
			}
			n := hits.Add(1)
			_, _ = fmt.Fprintf(w, "data: msg-%d\n\n", n)
			flusher.Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer srv.Close()

	c, err := httpc.NewClient(httpc.ClientConfig{BaseURL: srv.URL}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	stopErr := errors.New("stop stream")
	err = c.StreamSSE(context.Background(), "/stream", func(ev, data string) error {
		if strings.HasPrefix(data, "msg-") {
			return stopErr
		}
		return nil
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("err = %v, want stopErr", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	err = c.StreamSSE(ctx, "/stream", func(ev, data string) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}
