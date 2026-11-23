package consul_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/consul"
)

func TestListRecursive(t *testing.T) {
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
			query:      r.URL.RawQuery,
			recurse:    r.URL.Query().Has("recurse"),
			datacenter: r.URL.Query().Get("dc"),
		}
		mu.Unlock()
		writeEntries(w,
			entry("flecta/db/host", "db.internal"),
			entry("flecta/db/port", "5432"),
			entry("flecta/db/options", `{"pool":10,"readonly":false}`),
			entry("flecta/db/nested/flag", "true"),
			entry("flecta/db/nested/", ""),
			nullEntry("flecta/db/empty"),
			entry("flecta/db/", ""),
			entry("flecta/db-extra/x", "must-be-skipped"),
			entry("flecta/other/x", "must-be-skipped"),
		)
	})

	c := newClient(t, srv)
	gotValues, err := c.List(t.Context(), "db")
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	want := map[string]any{
		"host":        "db.internal",
		"port":        float64(5432),
		"options":     map[string]any{"pool": float64(10), "readonly": false},
		"nested/flag": true,
		"empty":       "",
	}
	if !reflect.DeepEqual(gotValues, want) {
		t.Fatalf("values = %#v, want %#v", gotValues, want)
	}
	for _, absent := range []string{"", "nested/", "db-extra/x", "other/x"} {
		if _, ok := gotValues[absent]; ok {
			t.Fatalf("key %q must not be in result: %#v", absent, gotValues)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if got.method != http.MethodGet {
		t.Fatalf("method = %q, want GET", got.method)
	}
	if got.path != "/v1/kv/flecta/db/" {
		t.Fatalf("path = %q, want /v1/kv/flecta/db/", got.path)
	}
	if !got.recurse {
		t.Fatalf("query = %q, want recurse", got.query)
	}
	if got.query != "recurse" {
		t.Fatalf("query = %q, want valueless ?recurse", got.query)
	}
	if got.token != "test-token" {
		t.Fatalf("X-Consul-Token = %q, want test-token", got.token)
	}
	if got.datacenter != "" {
		t.Fatalf("dc = %q, want empty", got.datacenter)
	}
}

func TestListRoot(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeEntries(w,
			entry("flecta/version", "1.2.3"),
			entry("flecta/db/host", "db.internal"),
			entry("flecta", `"exact-key-is-not-a-child"`),
			entry("flecta/", ""),
		)
	})

	c := newClient(t, srv)
	got, err := c.List(t.Context(), "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := map[string]any{
		"version": "1.2.3",
		"db/host": "db.internal",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("values = %#v, want %#v", got, want)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/kv/flecta/" {
		t.Fatalf("path = %q, want /v1/kv/flecta/", path)
	}
}

func TestListPrefixNormalization(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeEntries(w, entry("flecta/db/host", "db.internal"))
	})

	c := newClientWith(t, &consul.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Prefix:  "/flecta/",
		Timeout: time.Second,
	})
	got, err := c.List(t.Context(), "  /db/  ")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if want := map[string]any{"host": "db.internal"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("values = %#v, want %#v", got, want)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/kv/flecta/db/" {
		t.Fatalf("path = %q, want /v1/kv/flecta/db/", path)
	}
}

func TestListDatacenter(t *testing.T) {
	var (
		mu      sync.Mutex
		query   string
		dc      string
		recurse bool
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		query = r.URL.RawQuery
		dc = r.URL.Query().Get("dc")
		recurse = r.URL.Query().Has("recurse")
		mu.Unlock()
		writeEntries(w, entry("flecta/db/host", "db.internal"))
	})

	c := newClientWith(t, &consul.Section{
		Addr:       srv.URL,
		Token:      "test-token",
		Datacenter: "dc2",
		Timeout:    time.Second,
	})
	if _, err := c.List(t.Context(), "db"); err != nil {
		t.Fatalf("list: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if dc != "dc2" {
		t.Fatalf("dc = %q, want dc2", dc)
	}
	if !recurse {
		t.Fatalf("query = %q, want recurse", query)
	}
}

func TestListNotFound(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "404", status: http.StatusNotFound, body: "Key not found"},
		{name: "empty array", status: http.StatusOK, body: "[]"},
		// Имя каталога с завершающим слешем не попадает в результат, поэтому
		// список остаётся пустым.
		{name: "directory only", status: http.StatusOK, body: `[{"Key":"flecta/db/","Value":""}]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, tc.status, tc.body)
			})
			c := newClient(t, srv)

			got, err := c.List(t.Context(), "db")
			if !errors.Is(err, consul.ErrNotFound) {
				t.Fatalf("want ErrNotFound, got %v", err)
			}
			if got != nil {
				t.Fatalf("values = %#v, want nil", got)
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

func TestListBrokenResponse(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "not json", body: "not json at all", want: "decode response"},
		{name: "object", body: `{}`, want: "decode response"},
		{name: "bad base64", body: `[{"Key":"flecta/db/host","Value":"!!!"}]`, want: "decode value"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			})
			c := newClient(t, srv)

			got, err := c.List(t.Context(), "db")
			if err == nil {
				t.Fatalf("want error, got values %#v", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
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
