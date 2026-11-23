package vault_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/vault"
)

// secretServer отдаёт один и тот же секрет на любой запрос.
func secretServer(t *testing.T, fields map[string]any) *vault.Client {
	t.Helper()
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeKV2(w, fields)
	})
	return newClient(t, srv)
}

func TestProps(t *testing.T) {
	c := secretServer(t, map[string]any{
		"host":     "db.internal",
		"port":     "5432",
		"password": "s3cr3t",
		"timeout":  "2s",
		"replicas": 2,
	})

	props, err := c.Props(t.Context(), "app")
	if err != nil {
		t.Fatalf("props: %v", err)
	}

	host, err := props.Get[string]("host")
	if err != nil || host != "db.internal" {
		t.Fatalf("host = %q, %v", host, err)
	}
	port, err := props.Get[int]("port")
	if err != nil || port != 5432 {
		t.Fatalf("port = %d, %v", port, err)
	}
	pass, err := props.Get[config.Secret]("password")
	if err != nil || pass.Reveal() != "s3cr3t" {
		t.Fatalf("password = %v, %v", pass, err)
	}
	ttl, err := props.Get[time.Duration]("timeout")
	if err != nil || ttl != 2*time.Second {
		t.Fatalf("timeout = %v, %v", ttl, err)
	}
	replicas, err := props.Get[int]("replicas")
	if err != nil || replicas != 2 {
		t.Fatalf("replicas = %d, %v", replicas, err)
	}
	if props.Has("missing") {
		t.Fatal("Has(missing) = true, want false")
	}
}

func TestBind(t *testing.T) {
	// Bind — strict JSON-декод: числа и bool приходят из Vault нативными.
	c := secretServer(t, map[string]any{
		"host":     "db.internal",
		"port":     5432,
		"password": "s3cr3t",
		"timeout":  "2s",
		"replicas": 2,
	})

	var cfg struct {
		Host     string        `json:"host"`
		Port     int           `json:"port"`
		Password config.Secret `json:"password"`
		Timeout  time.Duration `json:"timeout"`
		Replicas int           `json:"replicas"`
	}
	if err := c.Bind(t.Context(), "app", &cfg); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if cfg.Host != "db.internal" || cfg.Port != 5432 || cfg.Replicas != 2 {
		t.Fatalf("bind = %#v", cfg)
	}
	if cfg.Password.Reveal() != "s3cr3t" {
		t.Fatalf("password = %v, want s3cr3t", cfg.Password)
	}
	if cfg.Timeout != 2*time.Second {
		t.Fatalf("timeout = %v, want 2s", cfg.Timeout)
	}
}

func TestBindStrict(t *testing.T) {
	c := secretServer(t, map[string]any{"host": "db", "unexpected": "value"})

	var cfg struct {
		Host string `json:"host"`
	}
	err := c.Bind(t.Context(), "app", &cfg)
	if err == nil {
		t.Fatal("want strict decode error for unknown field")
	}
}

func TestBindDoesNotCoerceStrings(t *testing.T) {
	// Bind — это config.Props.Bind: строки в числа не конвертируются.
	// Штатный путь для строковых значений — Props.Get по одному полю.
	c := secretServer(t, map[string]any{"port": "5432"})

	var cfg struct {
		Port int `json:"port"`
	}
	if err := c.Bind(t.Context(), "app", &cfg); err == nil {
		t.Fatal("Bind must not coerce string into int")
	}

	props, err := c.Props(t.Context(), "app")
	if err != nil {
		t.Fatalf("props: %v", err)
	}
	port, err := props.Get[int]("port")
	if err != nil || port != 5432 {
		t.Fatalf("props.Get[int] = %d, %v; want 5432", port, err)
	}
}

func TestBindNilDestination(t *testing.T) {
	c := secretServer(t, map[string]any{"host": "db"})
	err := c.Bind(t.Context(), "app", nil)
	if err == nil || !strings.Contains(err.Error(), "nil destination") {
		t.Fatalf("want nil destination error, got %v", err)
	}
}

func TestPropsPropagatesVaultError(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusForbidden, `{"errors":["permission denied"]}`)
	})
	c := newClient(t, srv)

	if _, err := c.Props(t.Context(), "app"); !errors.Is(err, vault.ErrForbidden) {
		t.Fatalf("props: want ErrForbidden, got %v", err)
	}
	var cfg struct {
		Host string `json:"host"`
	}
	if err := c.Bind(t.Context(), "app", &cfg); !errors.Is(err, vault.ErrForbidden) {
		t.Fatalf("bind: want ErrForbidden, got %v", err)
	}
}
