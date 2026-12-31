package httpc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
)

type liveRoundTrip func(*http.Request) (*http.Response, error)

func (f liveRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type liveTrackedBody struct {
	r      *strings.Reader
	reads  int
	closes int
}

func (b *liveTrackedBody) Read(p []byte) (int, error) {
	b.reads++
	return b.r.Read(p)
}
func (b *liveTrackedBody) Close() error {
	b.closes++
	return nil
}

func liveTestClient(t *testing.T, name string) *Client {
	t.Helper()
	mgr, err := NewManager(&Section{Clients: map[string]ClientConfig{
		name: {BaseURL: "http://127.0.0.1:8123/base", Retries: 3, Headers: map[string]string{"X-Default": "named", "X-Override": "default"}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := mgr.Client(name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func liveRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "/chat", strings.NewReader("input"))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestWithHTTPClientManagerCopyIsolation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "manager")
	}))
	defer srv.Close()
	mgr, err := NewManager(&Section{Clients: map[string]ClientConfig{
		"same": {BaseURL: srv.URL, DisableProxy: true},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := mgr.Client("same")
	if err != nil {
		t.Fatal(err)
	}
	b, err := mgr.Client("same")
	if err != nil {
		t.Fatal(err)
	}
	customCalls := 0
	transport := liveRoundTrip(func(req *http.Request) (*http.Response, error) {
		customCalls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("override")), Header: make(http.Header), Request: req}, nil
	})
	supplied := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if a.WithHTTPClient(supplied) != a {
		t.Fatal("receiver not returned")
	}
	supplied.Timeout = time.Nanosecond
	supplied.Transport = liveRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("caller mutated the supplied client")
	})
	if a.http == supplied || a.streamHTTP == supplied || a.http.Timeout != 2*time.Second || a.streamHTTP.Timeout != 2*time.Second {
		t.Fatal("HTTP client value was not copied")
	}
	old := a.http
	if a.WithHTTPClient(nil) != a || a.http != old || (*Client)(nil).WithHTTPClient(supplied) != nil {
		t.Fatal("nil override must be a no-op")
	}

	c, err := mgr.Client("same")
	if err != nil {
		t.Fatal(err)
	}
	for i, entry := range []struct {
		client *Client
		want   string
	}{{a, "override"}, {b, "manager"}, {c, "manager"}} {
		err := entry.client.StreamResponse(context.Background(), liveRequest(t), func(resp *http.Response) error {
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			if string(body) != entry.want {
				t.Errorf("client copy %d: body=%q, want %q", i, body, entry.want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := entry.client.Do(context.Background(), liveRequest(t), (*http.Response)(nil))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(body) != entry.want {
			t.Fatalf("buffered client copy %d: body=%q err=%v", i, body, err)
		}
	}
	if customCalls != 2 {
		t.Fatalf("override calls=%d, want 2", customCalls)
	}
}

func TestStreamResponseBodyLifecycleAndErrors(t *testing.T) {
	sentinel := errors.New("consumer stopped")
	for _, tc := range []struct {
		name      string
		status    int
		consumer  error
		wantCalls int
	}{
		{"success", http.StatusOK, nil, 1},
		{"consumer_error", http.StatusOK, sentinel, 1},
		{"non2xx_unread", http.StatusTooManyRequests, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := liveTestClient(t, tc.name)
			body := &liveTrackedBody{r: strings.NewReader("unbuffered")}
			roundTrips, consumes := 0, 0
			c.WithHTTPClient(&http.Client{Transport: liveRoundTrip(func(req *http.Request) (*http.Response, error) {
				roundTrips++
				return &http.Response{StatusCode: tc.status, Header: http.Header{"X-Error-Code": {"blocked"}}, Body: body, Request: req}, nil
			})})
			err := c.StreamResponse(context.Background(), liveRequest(t), func(resp *http.Response) error {
				consumes++
				if resp.Body != body || body.reads != 0 || body.closes != 0 {
					t.Fatal("body was not live at callback entry")
				}
				return tc.consumer
			})
			if roundTrips != 1 || consumes != tc.wantCalls || body.reads != 0 || body.closes != 1 {
				t.Fatalf("roundTrips=%d consumes=%d reads=%d closes=%d", roundTrips, consumes, body.reads, body.closes)
			}
			if tc.status != http.StatusOK {
				var he *Error
				if !errors.As(err, &he) || he.Status != tc.status || he.Code != "blocked" || len(he.Body) != 0 {
					t.Fatalf("unexpected non2xx error: %#v", err)
				}
			} else if err != tc.consumer {
				t.Fatalf("consumer error not preserved: %v", err)
			}
		})
	}
}

func TestStreamResponsePreCanceledDoesNotPrepareOrSend(t *testing.T) {
	c := liveTestClient(t, "pre-cancel")
	tokenCalls, roundTrips := 0, 0
	c.WithTokenSource(func(context.Context) string {
		tokenCalls++
		return "token"
	})
	c.WithHTTPClient(&http.Client{Transport: liveRoundTrip(func(*http.Request) (*http.Response, error) {
		roundTrips++
		return nil, errors.New("unexpected request")
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := c.StreamResponse(ctx, liveRequest(t), func(*http.Response) error {
		t.Error("canceled request invoked callback")
		return nil
	})
	if !errors.Is(err, context.Canceled) || tokenCalls != 0 || roundTrips != 0 {
		t.Fatalf("err=%v tokenCalls=%d roundTrips=%d", err, tokenCalls, roundTrips)
	}
}

func TestStreamResponsePrepareRequestOnce(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "defaults", true: "explicit"}[explicit], func(t *testing.T) {
			c := liveTestClient(t, "prepare")
			ctx := web.WithRequestID(context.Background(), "ctx-id")
			tokenCalls, roundTrips := 0, 0
			c.WithTokenSource(func(ctx context.Context) string {
				tokenCalls++
				if web.RequestIDFrom(ctx) != "ctx-id" {
					t.Error("token source lost context request ID")
				}
				return "token"
			})
			req := liveRequest(t)
			req.Header.Set("X-Override", "caller")
			wantAuth, wantID, wantTokens := "Bearer token", "ctx-id", 1
			if explicit {
				req.Header.Set("Authorization", "Bearer caller")
				req.Header.Set("X-Request-ID", "caller-id")
				wantAuth, wantID, wantTokens = "Bearer caller", "caller-id", 0
			}
			c.WithHTTPClient(&http.Client{Transport: liveRoundTrip(func(call *http.Request) (*http.Response, error) {
				roundTrips++
				defer call.Body.Close()
				payload, err := io.ReadAll(call.Body)
				if err != nil {
					return nil, err
				}
				if call == req || call.URL.String() != "http://127.0.0.1:8123/base/chat" || string(payload) != "input" || call.Method != http.MethodPost ||
					call.Header.Get("Authorization") != wantAuth || call.Header.Get("X-Request-ID") != wantID || call.Header.Get("X-Default") != "named" ||
					call.Header.Get("X-Override") != "caller" || call.Header.Get("Content-Type") != "application/json" || web.RequestIDFrom(call.Context()) != "ctx-id" {
					t.Errorf("unexpected prepared request: method=%s URL=%s", call.Method, call.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header), Request: call}, nil
			})})
			err := c.StreamResponse(ctx, req, func(*http.Response) error { return nil })
			if err != nil || roundTrips != 1 || tokenCalls != wantTokens {
				t.Fatalf("err=%v roundTrips=%d tokenCalls=%d", err, roundTrips, tokenCalls)
			}
			if req.URL.String() != "/chat" || req.Header.Get("X-Default") != "" || req.Header.Get("Content-Type") != "" || (!explicit && (req.Header.Get("Authorization") != "" || req.Header.Get("X-Request-ID") != "")) {
				t.Fatal("original request headers or URL were mutated")
			}
		})
	}
}

type liveEventObserver struct {
	name   string
	events []Event
}

func (o *liveEventObserver) Observe(_ context.Context, event Event) {
	if event.Client == o.name {
		o.events = append(o.events, event)
	}
}

func TestStreamResponseObserverExactlyOneAttempt(t *testing.T) {
	name := "live-response-observer-contract"
	rec := &liveEventObserver{name: name}
	RegisterObserver(rec)
	t.Cleanup(func() {
		observerMu.Lock()
		defer observerMu.Unlock()
		for i, observer := range observers {
			if observer == rec {
				observers = append(observers[:i], observers[i+1:]...)
				return
			}
		}
	})
	sentinel := errors.New("consumer error")
	networkFailure := errors.New("transport error")
	for _, tc := range []struct {
		name    string
		status  int
		network error
		consume error
	}{
		{"success", http.StatusOK, nil, nil},
		{"consumer", http.StatusOK, nil, sentinel},
		{"non2xx", http.StatusBadGateway, nil, nil},
		{"network", 0, networkFailure, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := liveTestClient(t, name)
			c.WithHTTPClient(&http.Client{Transport: liveRoundTrip(func(req *http.Request) (*http.Response, error) {
				if tc.network != nil {
					return nil, tc.network
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("body")), Header: make(http.Header), Request: req}, nil
			})})
			before := len(rec.events)
			start := time.Now()
			var callbackAt time.Duration
			err := c.StreamResponse(context.Background(), liveRequest(t), func(*http.Response) error {
				callbackAt = time.Since(start)
				return tc.consume
			})
			if len(rec.events) != before+1 {
				t.Fatalf("observer events=%d, want 1", len(rec.events)-before)
			}
			ev := rec.events[before]
			if ev.Client != name || ev.Status != tc.status || ev.Method != http.MethodPost || ev.URL != "http://127.0.0.1:8123/base/chat" || ev.Duration <= 0 || ev.Err != err {
				t.Fatalf("unexpected event: %#v; returned %v", ev, err)
			}
			// Existing Duration semantics measure until headers, not consumption.
			if callbackAt > 0 && ev.Duration > callbackAt {
				t.Fatalf("observer duration=%v after callback started=%v", ev.Duration, callbackAt)
			}
			if tc.network != nil && !errors.Is(err, tc.network) {
				t.Fatalf("transport error not preserved: %v", err)
			}
			if tc.consume != nil && err != tc.consume {
				t.Fatalf("consumer error not preserved: %v", err)
			}
		})
	}
}
