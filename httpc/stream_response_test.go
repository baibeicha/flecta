package httpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamResponsePOSTIncrementalAndCancel(t *testing.T) {
	cancelObserved := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || string(b) != "input" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("X-Test") != "sequence" {
			t.Error("bad method/body/headers")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "first\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(cancelObserved)
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	mgr, e := NewManager(&Section{Clients: map[string]ClientConfig{"local": {BaseURL: srv.URL, Retries: 3, DisableProxy: true}}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	c, e := mgr.Client("local")
	if e != nil {
		t.Fatal(e)
	}
	c.WithTokenSource(func(context.Context) string { return "token" })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "POST", "/chat", strings.NewReader("input"))
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("X-Test", "sequence")
	e = c.StreamResponse(ctx, req, func(resp *http.Response) error {
		p := make([]byte, 6)
		if _, e := io.ReadFull(resp.Body, p); e != nil {
			return e
		}
		if string(p) != "first\n" {
			return errors.New("not incremental")
		}
		cancel()
		_, e := resp.Body.Read(p)
		return e
	})
	if !errors.Is(e, context.Canceled) {
		t.Fatalf("wanted cancellation, got %v", e)
	}
	select {
	case <-cancelObserved:
	case <-time.After(time.Second):
		t.Fatal("cancel not delivered")
	}
}
func TestStreamResponseNoRetryOrRedirect(t *testing.T) {
	var calls atomic.Int32
	redirect := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	defer redirect.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/busy" {
			w.WriteHeader(429)
			return
		}
		http.Redirect(w, r, redirect.URL, 307)
	}))
	defer srv.Close()
	mgr, e := NewManager(&Section{Clients: map[string]ClientConfig{"local": {BaseURL: srv.URL, Retries: 5}}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	c, e := mgr.Client("local")
	if e != nil {
		t.Fatal(e)
	}
	c.WithHTTPClient(&http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: time.Second})
	for _, op := range []string{"/busy", "/redirect"} {
		req, _ := http.NewRequest("POST", op, strings.NewReader("input"))
		e = c.StreamResponse(context.Background(), req, func(*http.Response) error { t.Error("non2xx callback invoked"); return nil })
		var he *Error
		if !errors.As(e, &he) {
			t.Fatalf("expected HTTP error: %v", e)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("got %d requests", calls.Load())
	}
}
