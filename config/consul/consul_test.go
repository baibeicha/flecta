package consul_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/consul"
)

// capturedRequest — снимок запроса, который увидел фейковый Consul.
type capturedRequest struct {
	method     string
	path       string
	token      string
	accept     string
	query      string
	recurse    bool
	datacenter string
}

func TestGetJSONObject(t *testing.T) {
	var (
		mu  sync.Mutex
		got capturedRequest
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = capturedRequest{
			method:     r.Method,
			path:       r.URL.Path,
			token:      r.Header.Get("X-Consul-Token"),
			accept:     r.Header.Get("Accept"),
			query:      r.URL.RawQuery,
			recurse:    r.URL.Query().Has("recurse"),
			datacenter: r.URL.Query().Get("dc"),
		}
		mu.Unlock()
		writeEntries(w, entry("flecta/app", `{"host":"db.internal","port":5432,"tls":true}`))
	})

	c := newClient(t, srv)
	value, err := c.Get(t.Context(), "app")
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	want := map[string]any{
		"host": "db.internal",
		"port": float64(5432),
		"tls":  true,
	}
	if !reflect.DeepEqual(value, want) {
		t.Fatalf("value = %#v, want %#v", value, want)
	}

	mu.Lock()
	defer mu.Unlock()
	if got.method != http.MethodGet {
		t.Fatalf("method = %q, want GET", got.method)
	}
	if got.path != "/v1/kv/flecta/app" {
		t.Fatalf("path = %q, want /v1/kv/flecta/app", got.path)
	}
	if got.token != "test-token" {
		t.Fatalf("X-Consul-Token = %q, want test-token", got.token)
	}
	if got.accept != "application/json" {
		t.Fatalf("Accept = %q, want application/json", got.accept)
	}
	if got.recurse {
		t.Fatalf("query = %q, want no recurse for Get", got.query)
	}
	if got.datacenter != "" {
		t.Fatalf("dc = %q, want empty", got.datacenter)
	}
}

func TestGetPlainValue(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want any
	}{
		{name: "plain string", raw: "postgres://db/app", want: "postgres://db/app"},
		{name: "json string", raw: `"quoted-value"`, want: "quoted-value"},
		{name: "json number", raw: "5432", want: float64(5432)},
		{name: "json bool", raw: "true", want: true},
		{name: "json array", raw: `[1,"two"]`, want: []any{float64(1), "two"}},
		{name: "json null", raw: "null", want: nil},
		{name: "broken json is plain", raw: `{"host":`, want: `{"host":`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeEntries(w, entry("flecta/app/dsn", tc.raw))
			})
			c := newClient(t, srv)

			got, err := c.Get(t.Context(), "app/dsn")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			want := map[string]any{"dsn": tc.want}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("value = %#v, want %#v", got, want)
			}
		})
	}
}

func TestGetEmptyValue(t *testing.T) {
	tests := []struct {
		name  string
		entry kvEntry
	}{
		{name: "empty bytes", entry: entry("flecta/app", "")},
		{name: "null value", entry: nullEntry("flecta/app")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeEntries(w, tc.entry)
			})
			c := newClient(t, srv)

			got, err := c.Get(t.Context(), "app")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			want := map[string]any{"app": ""}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("value = %#v, want %#v", got, want)
			}
		})
	}
}

func TestGetEmptyKeyUsesPrefix(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeEntries(w, entry("flecta", `"root"`))
	})

	c := newClient(t, srv)
	got, err := c.Get(t.Context(), "")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if want := map[string]any{"flecta": "root"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("value = %#v, want %#v", got, want)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/kv/flecta" {
		t.Fatalf("path = %q, want /v1/kv/flecta", path)
	}
}

func TestGetKeyAndPrefixNormalization(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})

	c := newClientWith(t, &consul.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Prefix:  "/flecta/",
		Timeout: time.Second,
	})
	if _, err := c.Get(t.Context(), "  /app/  "); err != nil {
		t.Fatalf("get: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/kv/flecta/app" {
		t.Fatalf("path = %q, want /v1/kv/flecta/app", path)
	}
}

func TestGetAddrPathPrefix(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})

	c := newClientWith(t, &consul.Section{
		Addr:    srv.URL + "/proxy/",
		Token:   "test-token",
		Timeout: time.Second,
	})
	if _, err := c.Get(t.Context(), "app"); err != nil {
		t.Fatalf("get: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/proxy/v1/kv/flecta/app" {
		t.Fatalf("path = %q, want /proxy/v1/kv/flecta/app", path)
	}
}

func TestGetWithoutToken(t *testing.T) {
	header := make(chan string, 1)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		header <- r.Header.Get("X-Consul-Token")
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})
	c := newClientWith(t, &consul.Section{Addr: srv.URL, Timeout: time.Second})

	if _, err := c.Get(t.Context(), "app"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := <-header; got != "" {
		t.Fatalf("X-Consul-Token = %q, want empty", got)
	}
}

func TestGetDatacenter(t *testing.T) {
	var (
		mu  sync.Mutex
		got capturedRequest
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = capturedRequest{
			query:      r.URL.RawQuery,
			recurse:    r.URL.Query().Has("recurse"),
			datacenter: r.URL.Query().Get("dc"),
		}
		mu.Unlock()
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})

	c := newClientWith(t, &consul.Section{
		Addr:       srv.URL,
		Token:      "test-token",
		Datacenter: "dc2",
		Timeout:    time.Second,
	})
	if _, err := c.Get(t.Context(), "app"); err != nil {
		t.Fatalf("get: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got.datacenter != "dc2" {
		t.Fatalf("dc = %q, want dc2", got.datacenter)
	}
	if got.recurse {
		t.Fatalf("query = %q, want no recurse for Get", got.query)
	}
}

func TestGetErrorStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   error
	}{
		{name: "forbidden", status: http.StatusForbidden, want: consul.ErrForbidden},
		{name: "unauthorized", status: http.StatusUnauthorized, want: consul.ErrUnauthorized},
		{name: "server error", status: http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, tc.status, "boom-secret-value")
			})
			c := newClient(t, srv)

			got, err := c.Get(t.Context(), "app")
			if err == nil {
				t.Fatal("want error")
			}
			if got != nil {
				t.Fatalf("value = %#v, want nil", got)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("errors.Is(%v) = false: %v", tc.want, err)
			}
			if tc.want == nil {
				for _, sentinel := range []error{consul.ErrNotFound, consul.ErrForbidden, consul.ErrUnauthorized} {
					if errors.Is(err, sentinel) {
						t.Fatalf("unexpected errors.Is(%v): %v", sentinel, err)
					}
				}
			}

			var cerr *consul.Error
			if !errors.As(err, &cerr) {
				t.Fatalf("want *consul.Error, got %T: %v", err, err)
			}
			if cerr.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", cerr.StatusCode, tc.status)
			}
			if cerr.Method != http.MethodGet {
				t.Fatalf("method = %q, want GET", cerr.Method)
			}
			if cerr.Path != "flecta/app" {
				t.Fatalf("path = %q, want flecta/app", cerr.Path)
			}
			if !strings.Contains(err.Error(), "status") {
				t.Fatalf("error %q does not contain status", err)
			}
			if strings.Contains(err.Error(), "test-token") {
				t.Fatalf("token leaked into error: %v", err)
			}
			if strings.Contains(err.Error(), "boom-secret-value") {
				t.Fatalf("response body leaked into error: %v", err)
			}
		})
	}
}

func TestGetNotFound(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "404", status: http.StatusNotFound, body: "Key not found"},
		{name: "empty array", status: http.StatusOK, body: "[]"},
		{name: "null array", status: http.StatusOK, body: "null"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, tc.status, tc.body)
			})
			c := newClient(t, srv)

			got, err := c.Get(t.Context(), "app")
			if !errors.Is(err, consul.ErrNotFound) {
				t.Fatalf("want ErrNotFound, got %v", err)
			}
			if got != nil {
				t.Fatalf("value = %#v, want nil", got)
			}
			var cerr *consul.Error
			if tc.status == http.StatusNotFound {
				if !errors.As(err, &cerr) {
					t.Fatalf("want *consul.Error, got %T", err)
				}
				if cerr.StatusCode != http.StatusNotFound {
					t.Fatalf("status = %d, want 404", cerr.StatusCode)
				}
			} else if errors.As(err, &cerr) {
				t.Fatalf("empty response must not be *consul.Error: %v", err)
			}
		})
	}
}

func TestGetBrokenResponse(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "not json", body: "not json at all"},
		{name: "truncated", body: `[{"Key":`},
		{name: "object", body: `{}`},
		{name: "bad field type", body: `[{"Key":42}]`},
		{name: "empty body", body: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			})
			c := newClient(t, srv)

			got, err := c.Get(t.Context(), "app")
			if err == nil {
				t.Fatalf("want decode error, got value %#v", got)
			}
			if !strings.Contains(err.Error(), "decode response") {
				t.Fatalf("error %q does not look like decode error", err)
			}
			if errors.Is(err, consul.ErrNotFound) {
				t.Fatalf("decode error must not be ErrNotFound: %v", err)
			}
			var cerr *consul.Error
			if errors.As(err, &cerr) {
				t.Fatalf("decode error must not be *consul.Error: %v", err)
			}
		})
	}
}

func TestGetInvalidBase64(t *testing.T) {
	bad := "!!!not-base64!!!"
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeEntries(w, kvEntry{Key: "flecta/app", Value: &bad})
	})
	c := newClient(t, srv)

	got, err := c.Get(t.Context(), "app")
	if err == nil {
		t.Fatalf("want base64 error, got value %#v", got)
	}
	if !strings.Contains(err.Error(), "decode value") {
		t.Fatalf("error %q does not mention decode value", err)
	}
	if strings.Contains(err.Error(), bad) {
		t.Fatalf("raw value leaked into error: %v", err)
	}
}

func TestGetTimeout(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	c := newClientWith(t, &consul.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Timeout: 20 * time.Millisecond,
	})

	start := time.Now()
	got, err := c.Get(t.Context(), "app")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
	if got != nil {
		t.Fatalf("value = %#v, want nil", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %v, want ~20ms", elapsed)
	}
}

func TestGetCanceledContext(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})
	c := newClient(t, srv)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Get(ctx, "app"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestClose(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
	})
	c := newClient(t, srv)

	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := c.Get(t.Context(), "app"); !errors.Is(err, consul.ErrClosed) {
		t.Fatalf("get after close: want ErrClosed, got %v", err)
	}
	if _, err := c.List(t.Context(), ""); !errors.Is(err, consul.ErrClosed) {
		t.Fatalf("list after close: want ErrClosed, got %v", err)
	}

	var nilClient *consul.Client
	if _, err := nilClient.Get(t.Context(), "app"); err == nil || !strings.Contains(err.Error(), "nil client") {
		t.Fatalf("nil client Get: got %v, want nil client error", err)
	}
	if err := nilClient.Close(); err != nil {
		t.Fatalf("nil client Close: %v", err)
	}
}

func TestRedirectPolicy(t *testing.T) {
	t.Run("same host is followed", func(t *testing.T) {
		var (
			mu    sync.Mutex
			paths []string
		)
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/v1/kv/flecta/app" {
				http.Redirect(w, r, "/redirected", http.StatusFound)
				return
			}
			writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
		})
		c := newClient(t, srv)

		got, err := c.Get(t.Context(), "app")
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if want := map[string]any{"ok": "1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("value = %#v, want %#v", got, want)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 2 || paths[0] != "/v1/kv/flecta/app" || paths[1] != "/redirected" {
			t.Fatalf("paths = %v, want original and redirected request", paths)
		}
	})

	t.Run("cross host is refused", func(t *testing.T) {
		var hit atomic.Bool
		target := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			hit.Store(true)
			writeEntries(w, entry("flecta/app", `{"ok":"1"}`))
		})
		source := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		})
		c := newClient(t, source)

		got, err := c.Get(t.Context(), "app")
		if err == nil {
			t.Fatalf("want redirect error, got value %#v", got)
		}
		if !strings.Contains(err.Error(), "refusing redirect") {
			t.Fatalf("error %q does not mention refused redirect", err)
		}
		if hit.Load() {
			t.Fatal("token-bearing request reached another host")
		}
	})
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  *consul.Section
		want string
	}{
		{name: "nil section", cfg: nil, want: "nil config"},
		{name: "bad scheme", cfg: &consul.Section{Addr: "ftp://consul:8500"}, want: "scheme"},
		{name: "no host", cfg: &consul.Section{Addr: "https://"}, want: "host"},
		{name: "malformed", cfg: &consul.Section{Addr: "http://[::1"}, want: "invalid addr"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := consul.New(tc.cfg)
			if err == nil {
				t.Fatal("want error")
			}
			if c != nil {
				t.Fatalf("client = %#v, want nil", c)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestNewFillsDefaultsAndAcceptsSchemeLessAddr(t *testing.T) {
	for _, addr := range []string{"", "127.0.0.1:8500", "http://127.0.0.1:8500", "https://consul:8501"} {
		t.Run(addr, func(t *testing.T) {
			c, err := consul.New(&consul.Section{Addr: addr})
			if err != nil {
				t.Fatalf("new: %v", err)
			}
			if err := c.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

func TestNewIsLazy(t *testing.T) {
	// Порт закрыт: конструктор не должен ходить в сеть, иначе он бы упал.
	c, err := consul.New(&consul.Section{Addr: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestWithHTTPClient(t *testing.T) {
	body, err := json.Marshal([]kvEntry{entry("flecta/app", `{"ok":"1"}`)})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var (
		mu   sync.Mutex
		path string
	)
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(string(body))),
			Request:    r,
		}, nil
	})}

	c, err := consul.NewWithOptions(
		&consul.Section{Addr: "http://consul.invalid", Timeout: time.Second},
		consul.WithHTTPClient(hc),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = c.Close() }()

	got, err := c.Get(t.Context(), "app")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if want := map[string]any{"ok": "1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("value = %#v, want %#v", got, want)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/kv/flecta/app" {
		t.Fatalf("path = %q, want /v1/kv/flecta/app", path)
	}
}

// roundTripFunc — транспорт для подмены HTTP-клиента в тесте.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
