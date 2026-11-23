package toml_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/toml"
)

type AppConfig struct {
	Addr  string    `json:"addr" default:":8080"`
	Since time.Time `json:"since"`
	DB    *DBSection
}

type DBSection struct {
	DSN string `json:"dsn"`
}

func TestDecodeTree(t *testing.T) {
	src := `
[flecta.app]
addr = ":9090"
since = 2026-01-02T03:04:05Z

[flecta.app.db]
dsn = "postgres://localhost/app"
`
	v, err := (toml.Decoder{}).Decode([]byte(src))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	root := v.(map[string]any)
	app := root["flecta"].(map[string]any)["app"].(map[string]any)
	if app["addr"] != ":9090" {
		t.Fatalf("addr: %v", app["addr"])
	}
	if _, ok := app["since"].(time.Time); !ok {
		t.Fatalf("date not time.Time: %T", app["since"])
	}
	if db, ok := app["db"].(map[string]any); !ok || db["dsn"] != "postgres://localhost/app" {
		t.Fatalf("nested table: %v", app["db"])
	}
}

func TestLoaderWithTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `
[flecta.app]
addr = ":7070"
since = 2026-01-02T03:04:05Z
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	l := config.New(config.WithFile(path))
	if err := l.Register(config.Section{Path: "flecta.app", Type: reflect.TypeFor[AppConfig]()}); err != nil {
		t.Fatal(err)
	}
	if err := l.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}

	v, _ := l.Value(reflect.TypeFor[AppConfig]())
	cfg := v.(*AppConfig)
	if cfg.Addr != ":7070" {
		t.Fatalf("addr: %q", cfg.Addr)
	}
	if cfg.Since.UTC().Format(time.RFC3339) != "2026-01-02T03:04:05Z" {
		t.Fatalf("time: %v", cfg.Since)
	}
}

func TestStrictTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[flecta.app]\nadr = \":1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	l := config.New(config.WithFile(path))
	if err := l.Register(config.Section{Path: "flecta.app", Type: reflect.TypeFor[AppConfig]()}); err != nil {
		t.Fatal(err)
	}
	err := l.Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), "adr") {
		t.Fatalf("want strict error about adr, got %v", err)
	}
}
