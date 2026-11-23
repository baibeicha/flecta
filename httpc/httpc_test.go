package httpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/httpc"
	"github.com/baibeicha/flecta/web"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newManager(t *testing.T, clients map[string]httpc.ClientConfig) *httpc.Manager {
	t.Helper()
	m, err := httpc.NewManager(&httpc.Section{Clients: clients}, discardLogger())
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func defaultClient(t *testing.T, cfg httpc.ClientConfig) *httpc.Client {
	t.Helper()
	m := newManager(t, map[string]httpc.ClientConfig{httpc.DefaultClientName: cfg})
	c, err := m.Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	return c
}

type user struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func TestTypedGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/api/users/7" {
			t.Errorf("path = %q, want /api/users/7", r.URL.Path)
		}
		if got := r.URL.Query().Get("expand"); got != "roles" {
			t.Errorf("query expand = %q, want roles", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":7,"name":"ann"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL + "/api"})
	got, err := httpc.Get[user](context.Background(), client, "/users/7?expand=roles")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 7 || got.Name != "ann" {
		t.Fatalf("got %+v", got)
	}
}

func TestEscapedPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/items/a/b" {
			t.Errorf("path = %q, want /api/items/a/b", r.URL.Path)
		}
		if !strings.Contains(r.RequestURI, "a%2Fb") {
			t.Errorf("RequestURI = %q, want escaped %%2F", r.RequestURI)
		}
		_, _ = io.WriteString(w, `{"id":1,"name":"ok"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL + "/api"})
	if _, err := httpc.Get[user](context.Background(), client, "/items/a%2Fb"); err != nil {
		t.Fatalf("Get: %v", err)
	}
}

func TestTypedPost(t *testing.T) {
	type createIn struct {
		Name string `json:"name"`
	}
	type createOut struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	var gotBody createIn
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":11,"name":"bob"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
	got, err := httpc.Post[createIn, createOut](context.Background(), client, "/users", createIn{Name: "bob"})
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if gotBody.Name != "bob" {
		t.Fatalf("request body = %+v", gotBody)
	}
	if got.ID != 11 || got.Name != "bob" {
		t.Fatalf("response = %+v", got)
	}
}

func TestTypedPutAndPatch(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	var methods []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method)
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"name":"ok"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
	put, err := httpc.Put[payload, payload](context.Background(), client, "/items/1", payload{Name: "a"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if put.Name != "ok" {
		t.Fatalf("Put response = %+v", put)
	}
	patch, err := httpc.Patch[payload, payload](context.Background(), client, "/items/1", payload{Name: "b"})
	if err != nil {
		t.Fatalf("Patch: %v", err)
	}
	if patch.Name != "ok" {
		t.Fatalf("Patch response = %+v", patch)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 2 || methods[0] != http.MethodPut || methods[1] != http.MethodPatch {
		t.Fatalf("methods = %v", methods)
	}
}

func TestTypedDelete(t *testing.T) {
	type deleted struct {
		Deleted bool `json:"deleted"`
	}

	t.Run("json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				t.Errorf("method = %s, want DELETE", r.Method)
			}
			_, _ = io.WriteString(w, `{"deleted":true}`)
		}))
		defer srv.Close()

		client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
		got, err := httpc.Delete[deleted](context.Background(), client, "/items/1")
		if err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if !got.Deleted {
			t.Fatalf("response = %+v", got)
		}
	})

	t.Run("no content", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
		got, err := httpc.Delete[deleted](context.Background(), client, "/items/2")
		if err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if got.Deleted {
			t.Fatalf("response = %+v", got)
		}
	})
}

func TestClientErrorNoRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"bad_request","message":"nope"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   3,
		RetryWait: time.Millisecond,
	})
	_, err := httpc.Get[user](context.Background(), client, "/users")

	var httpErr *httpc.Error
	if !errors.As(err, &httpErr) {
		t.Fatalf("want *httpc.Error, got %T: %v", err, err)
	}
	if httpErr.Status != http.StatusBadRequest {
		t.Fatalf("status = %d", httpErr.Status)
	}
	if httpErr.Code != "bad_request" {
		t.Fatalf("code = %q", httpErr.Code)
	}
	if !strings.Contains(string(httpErr.Body), "nope") {
		t.Fatalf("body = %q", httpErr.Body)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1 (4xx must not be retried)", calls.Load())
	}
}

func TestServerErrorRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":"boom"}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":1,"name":"ann"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   2,
		RetryWait: time.Millisecond,
	})
	got, err := httpc.Get[user](context.Background(), client, "/users/1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 1 {
		t.Fatalf("response = %+v", got)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
}

func TestPostIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   3,
		RetryWait: time.Millisecond,
	})
	_, err := httpc.Post[map[string]any, map[string]any](context.Background(), client, "/users", map[string]any{"name": "ann"})
	if err == nil {
		t.Fatal("want error")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1 (POST is not idempotent)", calls.Load())
	}
}

func TestPutRetriesReplayBody(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	var (
		calls  atomic.Int32
		mu     sync.Mutex
		bodies []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"name":"ok"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   1,
		RetryWait: time.Millisecond,
	})
	out, err := httpc.Put[payload, payload](context.Background(), client, "/items/1", payload{Name: "replay"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if out.Name != "ok" {
		t.Fatalf("response = %+v", out)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("bodies = %v", bodies)
	}
	for i, body := range bodies {
		if body != `{"name":"replay"}` {
			t.Fatalf("body %d = %q", i, body)
		}
	}
}

func TestNetworkErrorRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"id":1,"name":"ann"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   1,
		RetryWait: time.Millisecond,
	})
	got, err := httpc.Get[user](context.Background(), client, "/flaky")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 1 {
		t.Fatalf("response = %+v", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"id":2,"name":"ann"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:   srv.URL,
		Retries:   1,
		RetryWait: 5 * time.Second,
	})

	started := time.Now()
	got, err := httpc.Get[user](context.Background(), client, "/users/2")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 2 {
		t.Fatalf("response = %+v", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	if elapsed < 800*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("elapsed = %s, want ~1s (Retry-After must override retry_wait)", elapsed)
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, `{"id":1,"name":"late"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: srv.URL,
		Timeout: 50 * time.Millisecond,
	})

	started := time.Now()
	_, err := httpc.Get[user](context.Background(), client, "/slow")
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("want timeout error")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestHeadersAndTokenSource(t *testing.T) {
	type seen struct {
		Authorization string `json:"authorization"`
		RequestID     string `json:"request_id"`
		Static        string `json:"static"`
		Extra         string `json:"extra"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(seen{
			Authorization: r.Header.Get("Authorization"),
			RequestID:     r.Header.Get("X-Request-ID"),
			Static:        r.Header.Get("X-Static"),
			Extra:         r.Header.Get("X-Extra"),
		})
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: srv.URL,
		Headers: map[string]string{"X-Static": "cfg"},
	})
	var tokens atomic.Int32
	client = client.
		WithHeader("X-Extra", "extra").
		WithTokenSource(func(ctx context.Context) string {
			tokens.Add(1)
			if web.RequestIDFrom(ctx) != "req-42" {
				t.Errorf("token source lost request id: %q", web.RequestIDFrom(ctx))
			}
			return "tok-1"
		})

	ctx := web.WithRequestID(context.Background(), "req-42")
	got, err := httpc.Get[seen](ctx, client, "/echo")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Authorization != "Bearer tok-1" {
		t.Fatalf("Authorization = %q", got.Authorization)
	}
	if got.RequestID != "req-42" {
		t.Fatalf("X-Request-ID = %q", got.RequestID)
	}
	if got.Static != "cfg" || got.Extra != "extra" {
		t.Fatalf("static headers = %q/%q", got.Static, got.Extra)
	}
	if tokens.Load() != 1 {
		t.Fatalf("token source calls = %d, want 1", tokens.Load())
	}
}

type recordingObserver struct {
	mu     sync.Mutex
	events []httpc.Event
}

func (o *recordingObserver) Observe(_ context.Context, ev httpc.Event) {
	o.mu.Lock()
	o.events = append(o.events, ev)
	o.mu.Unlock()
}

func (o *recordingObserver) byClient(name string) []httpc.Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []httpc.Event
	for _, ev := range o.events {
		if ev.Client == name {
			out = append(out, ev)
		}
	}
	return out
}

func TestObserver(t *testing.T) {
	rec := &recordingObserver{}
	httpc.RegisterObserver(rec)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/retry" && calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		time.Sleep(time.Millisecond)
		_, _ = io.WriteString(w, `{"id":3,"name":"ann"}`)
	}))
	defer srv.Close()

	m := newManager(t, map[string]httpc.ClientConfig{
		"obs-ok": {
			BaseURL: srv.URL,
		},
		"obs-retry": {
			BaseURL:   srv.URL,
			Retries:   1,
			RetryWait: time.Millisecond,
		},
	})

	ok, err := m.Client("obs-ok")
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	if _, err := httpc.Get[user](context.Background(), ok, "/ok"); err != nil {
		t.Fatalf("Get: %v", err)
	}

	retrying, err := m.Client("obs-retry")
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	if _, err := httpc.Get[user](context.Background(), retrying, "/retry"); err != nil {
		t.Fatalf("Get: %v", err)
	}

	okEvents := rec.byClient("obs-ok")
	if len(okEvents) != 1 {
		t.Fatalf("obs-ok events = %d, want 1", len(okEvents))
	}
	ev := okEvents[0]
	if ev.Method != http.MethodGet || ev.Status != http.StatusOK || ev.Err != nil {
		t.Fatalf("event = %+v", ev)
	}
	if !strings.HasSuffix(ev.URL, "/ok") {
		t.Fatalf("event URL = %q", ev.URL)
	}
	if ev.Duration <= 0 {
		t.Fatalf("event duration = %s", ev.Duration)
	}

	retryEvents := rec.byClient("obs-retry")
	if len(retryEvents) != 2 {
		t.Fatalf("obs-retry events = %d, want 2 (one per attempt)", len(retryEvents))
	}
	if retryEvents[0].Status != http.StatusBadGateway || retryEvents[0].Err == nil {
		t.Fatalf("first attempt = %+v", retryEvents[0])
	}
	if retryEvents[1].Status != http.StatusOK || retryEvents[1].Err != nil {
		t.Fatalf("second attempt = %+v", retryEvents[1])
	}
}

func TestObserverNetworkError(t *testing.T) {
	rec := &recordingObserver{}
	httpc.RegisterObserver(rec)

	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: deadURL})
	if _, err := httpc.Get[user](context.Background(), client, "/x"); err == nil {
		t.Fatal("want network error")
	}

	events := rec.byClient("default")
	if len(events) == 0 {
		t.Fatal("no observer events")
	}
	ev := events[len(events)-1]
	if ev.Status != 0 || ev.Err == nil {
		t.Fatalf("event = %+v", ev)
	}
}

func TestUnknownClient(t *testing.T) {
	m := newManager(t, map[string]httpc.ClientConfig{
		"api": {BaseURL: "https://example.com"},
	})

	if _, err := m.Client("nope"); err == nil || !strings.Contains(err.Error(), "unknown client") {
		t.Fatalf("Client(nope) error = %v", err)
	}
	if _, err := m.Default(); err == nil || !strings.Contains(err.Error(), "unknown client") {
		t.Fatalf("Default error = %v", err)
	}
}

func TestNewManagerValidation(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		allow   bool
		wantErr bool
	}{
		{name: "empty", baseURL: "", wantErr: true},
		{name: "no scheme", baseURL: "example.com", wantErr: true},
		{name: "ftp", baseURL: "ftp://example.com", wantErr: true},
		{name: "valid", baseURL: "https://example.com"},
		{name: "valid with path", baseURL: "https://example.com/api/"},
		{name: "plaintext remote", baseURL: "http://example.com/api/", wantErr: true},
		{name: "plaintext remote allowed", baseURL: "http://example.com/api/", allow: true},
		{name: "plaintext loopback", baseURL: "http://127.0.0.1:8080/api"},
		{name: "plaintext localhost", baseURL: "http://localhost:8080"},
		{name: "plaintext ipv6 loopback", baseURL: "http://[::1]:8080"},
		{name: "plaintext loopback lookalike", baseURL: "http://localhost.evil.com", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
				"default": {BaseURL: tt.baseURL, AllowHTTP: tt.allow},
			}}, discardLogger())
			if tt.wantErr && err == nil {
				t.Fatalf("want error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNilAndEmptySection(t *testing.T) {
	m, err := httpc.NewManager(nil, nil)
	if err != nil {
		t.Fatalf("NewManager(nil): %v", err)
	}
	if _, err := m.Default(); err == nil {
		t.Fatal("Default on empty manager must fail")
	}

	m, err = httpc.NewManager(&httpc.Section{}, discardLogger())
	if err != nil {
		t.Fatalf("NewManager(empty): %v", err)
	}
	if _, err := m.Client("x"); err == nil {
		t.Fatal("Client on empty manager must fail")
	}
}

func TestJSONDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
	_, err := httpc.Get[user](context.Background(), client, "/broken")
	if err == nil {
		t.Fatal("want decode error")
	}
	if !strings.Contains(err.Error(), "decode response") {
		t.Fatalf("error = %v", err)
	}
}

func TestDoKeepsResponseBodyAndDoesNotMutateRequest(t *testing.T) {
	const body = `{"id":9,"name":"raw"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
	req, err := http.NewRequest(http.MethodGet, "/raw", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if req.URL.Path != "/raw" {
		t.Fatalf("original request was mutated: %q", req.URL.Path)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(data) != body {
		t.Fatalf("body = %q", data)
	}
}

func TestAbsoluteURLIsNotRebased(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"`+r.URL.Path+`"}`)
	}))
	defer target.Close()

	u, _ := url.Parse(target.URL)
	client := defaultClient(t, httpc.ClientConfig{BaseURL: "http://127.0.0.1:1", AllowAbsoluteURLs: true, AllowedHosts: []string{u.Host}})
	got, err := httpc.Get[user](context.Background(), client, target.URL+"/absolute")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != "/absolute" {
		t.Fatalf("response = %+v", got)
	}
}

// seenCredentials — заголовки, которые сервер увидел в запросе.
type seenCredentials struct {
	Authorization string `json:"authorization"`
	APIKey        string `json:"api_key"`
	UserAgent     string `json:"user_agent"`
	RequestID     string `json:"request_id"`
}

// credsServer возвращает сервер, который эхом отдаёт интересные заголовки.
func credsServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(seenCredentials{
			Authorization: r.Header.Get("Authorization"),
			APIKey:        r.Header.Get("X-Api-Key"),
			UserAgent:     r.Header.Get("User-Agent"),
			RequestID:     r.Header.Get("X-Request-ID"),
		})
	}))
}

func TestAbsoluteURLForeignHostStripsCredentials(t *testing.T) {
	target := credsServer(t)
	defer target.Close()

	u, _ := url.Parse(target.URL)
	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: "http://127.0.0.1:1", AllowAbsoluteURLs: true, AllowedHosts: []string{u.Host},
		Headers: map[string]string{
			"X-Api-Key":  "api-secret",
			"User-Agent": "flecta-test",
		},
	})
	var tokenCalls atomic.Int32
	client = client.WithTokenSource(func(context.Context) string {
		tokenCalls.Add(1)
		return "tok-secret"
	})

	ctx := web.WithRequestID(context.Background(), "req-42")
	got, err := httpc.Get[seenCredentials](ctx, client, target.URL+"/absolute")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if got.Authorization != "" {
		t.Fatalf("Authorization leaked to foreign host: %q", got.Authorization)
	}
	if got.APIKey != "" {
		t.Fatalf("client header leaked to foreign host: %q", got.APIKey)
	}
	if got.UserAgent != "flecta-test" {
		t.Fatalf("safe User-Agent was dropped: %q", got.UserAgent)
	}
	if got.RequestID != "req-42" {
		t.Fatalf("safe X-Request-ID was dropped: %q", got.RequestID)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("token source called for foreign host: %d", tokenCalls.Load())
	}
}

func TestAbsoluteURLSameHostKeepsCredentials(t *testing.T) {
	srv := credsServer(t)
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: srv.URL + "/api", AllowAbsoluteURLs: true, AllowedHosts: []string{u.Host},
		Headers: map[string]string{"X-Api-Key": "api-secret"},
	})
	var tokenCalls atomic.Int32
	client = client.WithTokenSource(func(context.Context) string {
		tokenCalls.Add(1)
		return "tok-1"
	})

	got, err := httpc.Get[seenCredentials](context.Background(), client, srv.URL+"/api/users")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Authorization != "Bearer tok-1" {
		t.Fatalf("Authorization on own host = %q", got.Authorization)
	}
	if got.APIKey != "api-secret" {
		t.Fatalf("client header on own host = %q", got.APIKey)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token source calls = %d, want 1", tokenCalls.Load())
	}
}

func TestPathEscapeRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"reached"}`)
	}))
	defer srv.Close()
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"reached"}`)
	}))
	defer foreign.Close()

	su, _ := url.Parse(srv.URL)
	fu, _ := url.Parse(foreign.URL)
	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: srv.URL + "/api", AllowAbsoluteURLs: true,
		AllowedHosts: []string{su.Host, fu.Host},
	})

	tests := []struct {
		name   string
		target string
	}{
		{name: "absolute same host dot dot", target: srv.URL + "/api/../admin"},
		{name: "absolute same host outside base", target: srv.URL + "/admin"},
		{name: "absolute foreign host dot dot", target: foreign.URL + "/api/../admin"},
		{name: "relative dot dot", target: "/../admin"},
		{name: "relative dot dot inside base", target: "/api/../users"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := httpc.Get[user](context.Background(), client, tt.target)
			if !errors.Is(err, httpc.ErrPathEscape) {
				t.Fatalf("Get(%q) error = %v, want ErrPathEscape", tt.target, err)
			}
		})
	}
}

func TestAbsoluteURLSchemeRestricted(t *testing.T) {
	client := defaultClient(t, httpc.ClientConfig{BaseURL: "http://127.0.0.1:1", AllowAbsoluteURLs: true, AllowedHosts: []string{"example.com"}})
	_, err := httpc.Get[user](context.Background(), client, "ftp://example.com/file")
	if err == nil {
		t.Fatal("want error for non-http(s) absolute URL")
	}
	if errors.Is(err, httpc.ErrPathEscape) {
		t.Fatalf("scheme error must not be ErrPathEscape: %v", err)
	}
	if !strings.Contains(err.Error(), "only http and https") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestEnableIdempotent(t *testing.T) {
	httpc.Enable()
	httpc.Enable()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":42,"name":"enabled"}`)
	}))
	defer srv.Close()

	app := flecta.New(flecta.Set("flecta.httpc.clients.default.base_url", srv.URL))
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	client, err := app.Container().Resolve[*httpc.Client]()
	if err != nil {
		t.Fatalf("Resolve *Client: %v", err)
	}
	got, err := httpc.Get[user](context.Background(), client, "/enabled")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 42 || got.Name != "enabled" {
		t.Fatalf("response = %+v", got)
	}
}

func TestErrorString(t *testing.T) {
	err := &httpc.Error{Status: http.StatusNotFound, Code: "not_found", Body: []byte(`{"message":"missing"}`)}
	msg := err.Error()
	// Тело ответа по умолчанию в текст ошибки не попадает.
	if strings.Contains(msg, "missing") {
		t.Fatalf("Error() leaks the response body: %q", msg)
	}
	for _, want := range []string{"404", "not_found"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("Error() = %q, want substring %q", msg, want)
		}
	}
	var nilErr *httpc.Error
	if nilErr.Error() == "" {
		t.Fatal("nil Error() must return text")
	}
}

func TestAbsoluteURLRejectedByDefault(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"reached"}`)
	}))
	defer target.Close()

	client := defaultClient(t, httpc.ClientConfig{BaseURL: "http://127.0.0.1:1"})
	_, err := httpc.Get[user](context.Background(), client, target.URL+"/absolute")
	if !errors.Is(err, httpc.ErrAbsoluteURL) {
		t.Fatalf("absolute URL must be rejected by default: %v", err)
	}
}

func TestAbsoluteURLAllowlistRejectsForeignHost(t *testing.T) {
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"allowed"}`)
	}))
	defer allowed.Close()
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"name":"foreign"}`)
	}))
	defer foreign.Close()

	u, _ := url.Parse(allowed.URL)
	client := defaultClient(t, httpc.ClientConfig{
		BaseURL: allowed.URL, AllowAbsoluteURLs: true, AllowedHosts: []string{u.Host},
	})
	if _, err := httpc.Get[user](context.Background(), client, foreign.URL+"/x"); !errors.Is(err, httpc.ErrAbsoluteURL) {
		t.Fatalf("foreign host must be rejected: %v", err)
	}
}

func TestAllowAbsoluteURLsRequiresAllowlist(t *testing.T) {
	_, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
		"default": {BaseURL: "http://127.0.0.1:1", AllowAbsoluteURLs: true},
	}}, discardLogger())
	if err == nil || !strings.Contains(err.Error(), "allowed_hosts") {
		t.Fatalf("allow_absolute_urls without allowlist: %v", err)
	}
}
