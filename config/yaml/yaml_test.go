package yaml_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/yaml"
)

type AppConfig struct {
	Addr  string    `json:"addr" default:":8080"`
	Port  int       `json:"port" default:"8080"`
	Tags  []string  `json:"tags"`
	Since time.Time `json:"since"`
}

func TestDecodeTree(t *testing.T) {
	src := `
flecta:
  app:
    addr: ":9090"
    debug: true
    tags: [a, b]
    since: 2026-01-02T03:04:05Z
  weird:
    1: one
`
	v, err := (yaml.Decoder{}).Decode([]byte(src))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("root type: %T", v)
	}
	app := root["flecta"].(map[string]any)["app"].(map[string]any)
	if app["addr"] != ":9090" || app["debug"] != true {
		t.Fatalf("scalars: %v", app)
	}
	if tags, ok := app["tags"].([]any); !ok || len(tags) != 2 {
		t.Fatalf("slice: %v", app["tags"])
	}
	weird := root["flecta"].(map[string]any)["weird"].(map[string]any)
	if weird["1"] != "one" {
		t.Fatalf("non-string key not normalized: %v", weird)
	}
}

func TestLoaderWithYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := `
flecta:
  app:
    addr: ":7070"
    since: 2026-01-02T03:04:05Z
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

	v, ok := l.Value(reflect.TypeFor[AppConfig]())
	if !ok {
		t.Fatal("section missing")
	}
	cfg := v.(*AppConfig)
	if cfg.Addr != ":7070" {
		t.Fatalf("addr: %q", cfg.Addr)
	}
	if cfg.Since.UTC().Format(time.RFC3339) != "2026-01-02T03:04:05Z" {
		t.Fatalf("time: %v", cfg.Since)
	}
	if cfg.Port != 8080 {
		t.Fatalf("default not applied: %v", cfg.Port)
	}
}

func TestStrictYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("flecta:\n  app:\n    adr: \":1\"\n"), 0o600); err != nil {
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

func TestAutoDiscoveryYML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte("flecta:\n  app:\n    addr: \":6060\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	l := config.New()
	if err := l.Register(config.Section{Path: "flecta.app", Type: reflect.TypeFor[AppConfig]()}); err != nil {
		t.Fatal(err)
	}
	if err := l.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	v, _ := l.Value(reflect.TypeFor[AppConfig]())
	if v.(*AppConfig).Addr != ":6060" {
		t.Fatalf("yml discovery failed: %q", v.(*AppConfig).Addr)
	}
}
