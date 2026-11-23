package db

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/config"
)

// TestDSNIsSecret: DSN — config.Secret, поэтому маскируется в JSON и дампе
// конфига, а исходное значение доступно только через Reveal().
func TestDSNIsSecret(t *testing.T) {
	const dsn = "postgres://app:hunter2@db:5432/app?sslmode=verify-full"

	c := Connection{Driver: "postgres", DSN: config.Secret(dsn)}
	if got := c.DSN.Reveal(); got != dsn {
		t.Fatalf("Reveal() = %q, want %q", got, dsn)
	}
	if got := c.DSN.String(); strings.Contains(got, "hunter2") {
		t.Fatalf("Secret.String() leaked the DSN: %q", got)
	}

	data, err := json.Marshal(Section{Driver: "postgres", DSN: config.Secret(dsn)})
	if err != nil {
		t.Fatalf("marshal section: %v", err)
	}
	if strings.Contains(string(data), "hunter2") {
		t.Fatalf("JSON leaked the DSN: %s", data)
	}
	if !strings.Contains(string(data), "REDACTED") {
		t.Fatalf("JSON must contain the redacted marker: %s", data)
	}
}

// TestSectionDSNFromConfig: JSON-строка (и config.Set) по-прежнему декодируется
// в config.Secret, а Dump маскирует DSN.
func TestSectionDSNFromConfig(t *testing.T) {
	const dsn = "file:secret.db?cache=shared"

	loader := config.New(
		config.Set("flecta.db.driver", "sqlite"),
		config.Set("flecta.db.dsn", dsn),
	)
	if err := loader.Register(config.Section{
		Path: "flecta.db",
		Type: reflect.TypeFor[Section](),
	}); err != nil {
		t.Fatalf("register section: %v", err)
	}
	if err := loader.Load(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}
	v, ok := loader.Value(reflect.TypeFor[Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	cfg, ok := v.(*Section)
	if !ok {
		t.Fatalf("section value is %T, want *Section", v)
	}
	if cfg.DSN.Reveal() != dsn {
		t.Fatalf("DSN.Reveal() = %q, want %q", cfg.DSN.Reveal(), dsn)
	}

	var dump bytes.Buffer
	if err := loader.Dump(&dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if strings.Contains(dump.String(), "secret.db") {
		t.Fatalf("config dump leaked the DSN:\n%s", dump.String())
	}
}

// TestSectionDefaultsQueryTimeout: тег default и queryTimeoutOf дают 30s.
func TestSectionDefaultsQueryTimeout(t *testing.T) {
	loader := config.New(config.Set("flecta.db.driver", "sqlite"), config.Set("flecta.db.dsn", "file:x.db"))
	if err := loader.Register(config.Section{Path: "flecta.db", Type: reflect.TypeFor[Section]()}); err != nil {
		t.Fatalf("register section: %v", err)
	}
	if err := loader.Load(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}
	v, _ := loader.Value(reflect.TypeFor[Section]())
	cfg := v.(*Section)
	if cfg.QueryTimeout != DefaultQueryTimeout {
		t.Fatalf("QueryTimeout = %v, want %v", cfg.QueryTimeout, DefaultQueryTimeout)
	}
	if cfg.AllowInsecureDSN {
		t.Fatal("AllowInsecureDSN must default to false")
	}
}
