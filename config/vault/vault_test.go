package vault_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/vault"
)

func TestGetKVv2(t *testing.T) {
	var (
		mu     sync.Mutex
		method string
		path   string
		token  string
		accept string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		method, path = r.Method, r.URL.Path
		token, accept = r.Header.Get("X-Vault-Token"), r.Header.Get("Accept")
		mu.Unlock()
		writeJSON(w, http.StatusOK, `{"data":{"data":{"username":"app","password":"s3cr3t"},"metadata":{"version":1}}}`)
	})

	c := newClient(t, srv) // mount=secret, kv_version=2 — дефолты секции
	got, err := c.Get(t.Context(), "app")
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if method != http.MethodGet {
		t.Fatalf("method = %q, want GET", method)
	}
	if path != "/v1/secret/data/app" {
		t.Fatalf("path = %q, want /v1/secret/data/app", path)
	}
	if token != "test-token" {
		t.Fatalf("X-Vault-Token = %q, want test-token", token)
	}
	if accept != "application/json" {
		t.Fatalf("Accept = %q, want application/json", accept)
	}
	want := map[string]any{"username": "app", "password": "s3cr3t"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("secret = %#v, want %#v", got, want)
	}
}

func TestGetUsesSectionPath(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		writeKV2(w, map[string]any{"ok": "1"})
	})
	c := newClientWith(t, &vault.Section{Addr: srv.URL, Token: "test-token", Path: "/apps/billing/"})

	for _, p := range []string{"", "   ", "/"} {
		if _, err := c.Get(t.Context(), p); err != nil {
			t.Fatalf("get %q: %v", p, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 3 {
		t.Fatalf("requests = %d, want 3", len(paths))
	}
	for i, got := range paths {
		if got != "/v1/secret/data/apps/billing" {
			t.Fatalf("request %d path = %q, want /v1/secret/data/apps/billing", i, got)
		}
	}
}

func TestGetKVv1(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeJSON(w, http.StatusOK, `{"data":{"host":"db.internal","port":5432}}`)
	})
	c := newClientWith(t, &vault.Section{Addr: srv.URL, Token: "test-token", Path: "app", KVVersion: 1})

	got, err := c.Get(t.Context(), "")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	mu.Lock()
	gotPath := path
	mu.Unlock()
	if gotPath != "/v1/secret/app" {
		t.Fatalf("path = %q, want /v1/secret/app", gotPath)
	}
	if got["host"] != "db.internal" {
		t.Fatalf("host = %#v, want db.internal", got["host"])
	}
	// encoding/json отдаёт числа как float64.
	if port, ok := got["port"].(float64); !ok || port != 5432 {
		t.Fatalf("port = %#v (%T), want 5432", got["port"], got["port"])
	}
}

func TestGetWithoutToken(t *testing.T) {
	header := make(chan string, 1)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		header <- r.Header.Get("X-Vault-Token")
		writeKV2(w, map[string]any{"ok": "1"})
	})
	// Token пуст — заголовок не отправляется (Vault Agent/анонимный прокси).
	c := newClientWith(t, &vault.Section{Addr: srv.URL, Path: "app", Timeout: time.Second})

	if _, err := c.Get(t.Context(), ""); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := <-header; got != "" {
		t.Fatalf("X-Vault-Token = %q, want empty", got)
	}
}

func TestGetCustomMountAndAddrPrefix(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
	)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		writeKV2(w, map[string]any{"ok": "1"})
	})
	// Vault за обратным прокси: префикс в addr сохраняется, mount чистится.
	c := newClientWith(t, &vault.Section{
		Addr:    srv.URL + "/proxy/",
		Token:   "test-token",
		Mount:   "/kv/",
		Path:    "/apps/billing",
		Timeout: time.Second,
	})

	if _, err := c.Get(t.Context(), ""); err != nil {
		t.Fatalf("get: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if path != "/proxy/v1/kv/data/apps/billing" {
		t.Fatalf("path = %q, want /proxy/v1/kv/data/apps/billing", path)
	}
}

func TestGetErrorStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   error
		msgs   []string
		leak   string
	}{
		{
			name:   "forbidden",
			status: http.StatusForbidden,
			body:   `{"errors":["permission denied"]}`,
			want:   vault.ErrForbidden,
			msgs:   []string{"status 403", "permission denied"},
		},
		{
			name:   "not found",
			status: http.StatusNotFound,
			body:   `{"errors":[]}`,
			want:   vault.ErrNotFound,
			msgs:   []string{"status 404"},
		},
		{
			name:   "unauthorized",
			status: http.StatusUnauthorized,
			body:   `{"errors":["invalid token"]}`,
			want:   vault.ErrUnauthorized,
			msgs:   []string{"status 401", "invalid token"},
		},
		{
			name:   "sealed without json",
			status: http.StatusServiceUnavailable,
			body:   "boom-secret-value",
			msgs:   []string{"status 503"},
			leak:   "boom-secret-value",
		},
		{
			name:   "sealed with errors",
			status: http.StatusBadRequest,
			body:   `{"errors":["Vault is sealed"]}`,
			msgs:   []string{"status 400", "Vault is sealed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, tc.status, tc.body)
			})
			c := newClient(t, srv)

			_, err := c.Get(t.Context(), "app")
			if err == nil {
				t.Fatal("want error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("errors.Is(%v) = false, want true", tc.want)
			}
			if tc.want == nil {
				for _, sentinel := range []error{vault.ErrNotFound, vault.ErrForbidden, vault.ErrUnauthorized} {
					if errors.Is(err, sentinel) {
						t.Fatalf("unexpected errors.Is(%v): %v", sentinel, err)
					}
				}
			}
			var verr *vault.Error
			if !errors.As(err, &verr) {
				t.Fatalf("want *vault.Error, got %T: %v", err, err)
			}
			if verr.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", verr.StatusCode, tc.status)
			}
			if verr.Method != http.MethodGet {
				t.Fatalf("method = %q, want GET", verr.Method)
			}
			if verr.Path != "app" {
				t.Fatalf("path = %q, want app", verr.Path)
			}
			for _, msg := range tc.msgs {
				if !strings.Contains(err.Error(), msg) {
					t.Fatalf("error %q does not contain %q", err, msg)
				}
			}
			if strings.Contains(err.Error(), "test-token") {
				t.Fatalf("token leaked into error: %v", err)
			}
			if tc.leak != "" && strings.Contains(err.Error(), tc.leak) {
				t.Fatalf("response body leaked into error: %v", err)
			}
		})
	}
}

func TestGetDecodeErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "truncated", body: `{"data":{"data":`},
		{name: "not json", body: `not json at all`},
		{name: "bad data object", body: `{"data":{"data":"nope"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			})
			c := newClient(t, srv)

			_, err := c.Get(t.Context(), "app")
			if err == nil {
				t.Fatal("want decode error")
			}
			if !strings.Contains(err.Error(), "decode") {
				t.Fatalf("error %q does not look like decode error", err)
			}
			if errors.Is(err, vault.ErrNotFound) {
				t.Fatalf("decode error must not be ErrNotFound: %v", err)
			}
			var verr *vault.Error
			if errors.As(err, &verr) {
				t.Fatalf("decode error must not be *vault.Error: %v", err)
			}
		})
	}
}

func TestGetEmptyData(t *testing.T) {
	tests := []struct {
		name      string
		kvVersion int
		body      string
		wantEmpty bool
		wantErr   error
	}{
		{
			name:      "kv2 null data",
			kvVersion: 2,
			body:      `{"data":{"data":null}}`,
			wantErr:   vault.ErrNotFound,
		},
		{
			name:      "kv2 null envelope",
			kvVersion: 2,
			body:      `{"data":null}`,
			wantErr:   vault.ErrNotFound,
		},
		{
			name:      "kv2 empty object",
			kvVersion: 2,
			body:      `{"data":{"data":{}}}`,
			wantEmpty: true,
		},
		{
			name:      "kv1 null data",
			kvVersion: 1,
			body:      `{"data":null}`,
			wantErr:   vault.ErrNotFound,
		},
		{
			name:      "kv1 empty envelope",
			kvVersion: 1,
			body:      `{}`,
			wantErr:   vault.ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			})
			c := newClientWith(t, &vault.Section{
				Addr:      srv.URL,
				Token:     "test-token",
				Path:      "app",
				KVVersion: tc.kvVersion,
				Timeout:   time.Second,
			})

			got, err := c.Get(t.Context(), "app")
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("want %v, got %v", tc.wantErr, err)
				}
				if got != nil {
					t.Fatalf("secret = %#v, want nil", got)
				}
			default:
				if err != nil {
					t.Fatalf("get: %v", err)
				}
				if tc.wantEmpty && (got == nil || len(got) != 0) {
					t.Fatalf("secret = %#v, want empty non-nil map", got)
				}
			}
		})
	}
}

func TestGetTimeout(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	c := newClientWith(t, &vault.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Path:    "app",
		Timeout: 20 * time.Millisecond,
	})

	start := time.Now()
	_, err := c.Get(t.Context(), "app")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %v, want ~20ms", elapsed)
	}
}

func TestGetCanceledContext(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeKV2(w, map[string]any{"ok": "1"})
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
		writeKV2(w, map[string]any{"ok": "1"})
	})
	c := newClient(t, srv)

	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := c.Get(t.Context(), "app"); !errors.Is(err, vault.ErrClosed) {
		t.Fatalf("get after close: want ErrClosed, got %v", err)
	}
	if err := c.Watch(t.Context(), "app", func(map[string]any) {}); !errors.Is(err, vault.ErrClosed) {
		t.Fatalf("watch after close: want ErrClosed, got %v", err)
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  *vault.Section
		want string
	}{
		{name: "nil section", cfg: nil, want: "nil config"},
		{name: "empty addr", cfg: &vault.Section{Path: "app"}, want: "addr is required"},
		{name: "bad scheme", cfg: &vault.Section{Addr: "ftp://vault", Path: "app"}, want: "scheme"},
		{name: "no host", cfg: &vault.Section{Addr: "https://", Path: "app"}, want: "host"},
		{name: "empty path", cfg: &vault.Section{Addr: "https://vault:8200"}, want: "path is required"},
		{name: "bad kv version", cfg: &vault.Section{Addr: "https://vault:8200", Path: "app", KVVersion: 3}, want: "kv_version"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := vault.New(tc.cfg)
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

func TestNewIsLazy(t *testing.T) {
	// Порт закрыт: конструктор не должен ходить в сеть, иначе он бы упал.
	c, err := vault.New(&vault.Section{Addr: "http://127.0.0.1:1", Path: "app"})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestSectionValidate(t *testing.T) {
	for _, kv := range []int{0, 1, 2} {
		if err := (&vault.Section{KVVersion: kv}).Validate(); err != nil {
			t.Fatalf("kv_version %d: unexpected error: %v", kv, err)
		}
	}
	for _, kv := range []int{-1, 3} {
		err := (&vault.Section{KVVersion: kv}).Validate()
		if err == nil {
			t.Fatalf("kv_version %d: want error", kv)
		}
		if !strings.Contains(err.Error(), "kv_version") {
			t.Fatalf("kv_version %d: error %q does not mention kv_version", kv, err)
		}
	}
}
