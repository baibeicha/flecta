package consul_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config/consul"
)

func TestEnable(t *testing.T) {
	t.Setenv("FLECTA_CONFIG", "")

	consul.Enable()
	consul.Enable() // повторный вызов не должен регистрировать компоненты заново

	logger := flecta.WithLogger(slog.New(slog.DiscardHandler))

	t.Run("defaults", func(t *testing.T) {
		var (
			mu  sync.Mutex
			got capturedRequest
		)
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = capturedRequest{
				method:  r.Method,
				path:    r.URL.Path,
				token:   r.Header.Get("X-Consul-Token"),
				query:   r.URL.RawQuery,
				recurse: r.URL.Query().Has("recurse"),
			}
			mu.Unlock()
			writeEntries(w, entry("flecta/app", `{"dsn":"postgres://db/app"}`))
		})

		app := flecta.New(
			flecta.Set("flecta.consul.addr", srv.URL),
			logger,
		)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*consul.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		db, err := c.Get(t.Context(), "app")
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if db["dsn"] != "postgres://db/app" {
			t.Fatalf("dsn = %#v", db["dsn"])
		}

		mu.Lock()
		defer mu.Unlock()
		if got.method != http.MethodGet {
			t.Fatalf("method = %q, want GET", got.method)
		}
		// Дефолт prefix=flecta доказывается путём запроса.
		if got.path != "/v1/kv/flecta/app" {
			t.Fatalf("path = %q, want /v1/kv/flecta/app", got.path)
		}
		if got.token != "" {
			t.Fatalf("X-Consul-Token = %q, want empty", got.token)
		}
		if got.recurse {
			t.Fatalf("query = %q, want no recurse for Get", got.query)
		}
	})

	t.Run("configured", func(t *testing.T) {
		var (
			mu  sync.Mutex
			got capturedRequest
		)
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = capturedRequest{
				path:       r.URL.Path,
				token:      r.Header.Get("X-Consul-Token"),
				datacenter: r.URL.Query().Get("dc"),
			}
			mu.Unlock()
			writeEntries(w, entry("custom/app", `{"dsn":"postgres://db/app"}`))
		})

		configPath := writeConfig(t, `{"flecta":{"consul":{`+
			`"addr":"`+srv.URL+`",`+
			`"token":"tok-1",`+
			`"prefix":"/custom/",`+
			`"datacenter":"dc2",`+
			`"timeout":"1s"}}}`)

		app := flecta.New(
			flecta.WithConfig(configPath),
			logger,
		)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*consul.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if _, err := c.Get(t.Context(), "app"); err != nil {
			t.Fatalf("get: %v", err)
		}

		mu.Lock()
		if got.path != "/v1/kv/custom/app" {
			mu.Unlock()
			t.Fatalf("path = %q, want /v1/kv/custom/app", got.path)
		}
		if got.token != "tok-1" {
			mu.Unlock()
			t.Fatalf("X-Consul-Token = %q, want tok-1", got.token)
		}
		if got.datacenter != "dc2" {
			mu.Unlock()
			t.Fatalf("dc = %q, want dc2", got.datacenter)
		}
		mu.Unlock()

		// Shutdown: app.Close закрывает клиент через lifecycle-контракт.
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("close app: %v", err)
		}
		if _, err := c.Get(t.Context(), "app"); !errors.Is(err, consul.ErrClosed) {
			t.Fatalf("get after app.Close: want ErrClosed, got %v", err)
		}
	})

	t.Run("set overrides section", func(t *testing.T) {
		var (
			mu  sync.Mutex
			got capturedRequest
		)
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = capturedRequest{
				path:       r.URL.Path,
				token:      r.Header.Get("X-Consul-Token"),
				datacenter: r.URL.Query().Get("dc"),
			}
			mu.Unlock()
			writeEntries(w, entry("other/app", `{"ok":"1"}`))
		})

		configPath := writeConfig(t, `{"flecta":{"consul":{`+
			`"addr":"`+srv.URL+`",`+
			`"token":"tok-1",`+
			`"prefix":"custom",`+
			`"datacenter":"dc1"}}}`)

		app := flecta.New(
			flecta.WithConfig(configPath),
			flecta.Set("flecta.consul.prefix", "other"),
			flecta.Set("flecta.consul.token", "tok-2"),
			flecta.Set("flecta.consul.datacenter", "dc3"),
			logger,
		)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*consul.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if _, err := c.Get(t.Context(), "app"); err != nil {
			t.Fatalf("get: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if got.path != "/v1/kv/other/app" {
			t.Fatalf("path = %q, want /v1/kv/other/app", got.path)
		}
		if got.token != "tok-2" {
			t.Fatalf("X-Consul-Token = %q, want tok-2", got.token)
		}
		if got.datacenter != "dc3" {
			t.Fatalf("dc = %q, want dc3", got.datacenter)
		}
	})

	t.Run("build without section uses defaults", func(t *testing.T) {
		// Секции нет: default-теги дают localhost, конструктор в сеть не ходит.
		app := flecta.New(logger)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*consul.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if c == nil {
			t.Fatal("client is nil")
		}
	})
}

// compile-time check: *consul.Client реализует lifecycle-контракт flecta.
var _ interface{ Shutdown(context.Context) error } = (*consul.Client)(nil)
