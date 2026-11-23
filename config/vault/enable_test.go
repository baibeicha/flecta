package vault_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config/vault"
)

func TestEnable(t *testing.T) {
	t.Setenv("FLECTA_CONFIG", "")

	var (
		mu     sync.Mutex
		paths  []string
		tokens []string
	)
	snapshot := func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...), append([]string(nil), tokens...)
	}

	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		tokens = append(tokens, r.Header.Get("X-Vault-Token"))
		mu.Unlock()
		writeKV2(w, map[string]any{"dsn": "postgres://db/app"})
	})

	vault.Enable()
	vault.Enable() // повторный вызов не должен регистрировать компоненты заново

	configPath := writeConfig(t, `{"flecta":{"vault":{"addr":"`+srv.URL+`","token":"tok-1","path":"app"}}}`)

	t.Run("required fields", func(t *testing.T) {
		app := flecta.New(flecta.WithLogger(slog.New(slog.DiscardHandler)))
		err := app.Build(t.Context())
		if err == nil {
			t.Fatal("build without addr and path must fail")
		}
		for _, want := range []string{"flecta.vault.addr: required", "flecta.vault.path: required"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("build resolves client", func(t *testing.T) {
		app := flecta.New(
			flecta.WithConfig(configPath),
			flecta.WithLogger(slog.New(slog.DiscardHandler)),
		)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*vault.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		got, err := c.Get(t.Context(), "")
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if got["dsn"] != "postgres://db/app" {
			t.Fatalf("dsn = %#v", got["dsn"])
		}

		// Дефолты секции: mount=secret, kv_version=2 — путь запроса это доказывает.
		reqPaths, reqTokens := snapshot()
		if !contains(reqPaths, "/v1/secret/data/app") {
			t.Fatalf("requests = %v, want /v1/secret/data/app", reqPaths)
		}
		if !contains(reqTokens, "tok-1") {
			t.Fatalf("tokens = %v, want tok-1", reqTokens)
		}

		// Shutdown: app.Close закрывает клиент через lifecycle-контракт.
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("close app: %v", err)
		}
		if _, err := c.Get(t.Context(), ""); !errors.Is(err, vault.ErrClosed) {
			t.Fatalf("get after app.Close: want ErrClosed, got %v", err)
		}
	})

	t.Run("set overrides section", func(t *testing.T) {
		app := flecta.New(
			flecta.WithConfig(configPath),
			flecta.Set("flecta.vault.path", "apps/billing"),
			flecta.Set("flecta.vault.token", "tok-2"),
			flecta.WithLogger(slog.New(slog.DiscardHandler)),
		)
		if err := app.Build(t.Context()); err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.Background()) })

		c, err := app.Container().Resolve[*vault.Client]()
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if _, err := c.Get(t.Context(), ""); err != nil {
			t.Fatalf("get: %v", err)
		}
		reqPaths, reqTokens := snapshot()
		if !contains(reqPaths, "/v1/secret/data/apps/billing") {
			t.Fatalf("requests = %v, want /v1/secret/data/apps/billing", reqPaths)
		}
		if !contains(reqTokens, "tok-2") {
			t.Fatalf("tokens = %v, want tok-2", reqTokens)
		}
	})
}

// contains сообщает, есть ли строка в срезе.
func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
