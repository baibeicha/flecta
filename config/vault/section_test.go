package vault_test

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/vault"
)

// loadVault прогоняет секцию flecta.vault через config.Loader.
func loadVault(t *testing.T, opts ...config.Option) (*config.Loader, error) {
	t.Helper()
	t.Setenv("FLECTA_CONFIG", "")
	l := config.New(opts...)
	if err := l.Register(config.Section{Path: "flecta.vault", Type: reflect.TypeFor[vault.Section]()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	return l, l.Load(context.Background())
}

func TestSectionDefaultsViaLoader(t *testing.T) {
	l, err := loadVault(t,
		config.Set("flecta.vault.addr", "https://vault:8200"),
		config.Set("flecta.vault.path", "apps/billing"),
	)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := l.Value(reflect.TypeFor[vault.Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	sec, ok := v.(*vault.Section)
	if !ok {
		t.Fatalf("section type = %T, want *vault.Section", v)
	}
	if sec.Addr != "https://vault:8200" || sec.Path != "apps/billing" {
		t.Fatalf("addr/path = %q/%q", sec.Addr, sec.Path)
	}
	if sec.Mount != vault.DefaultMount {
		t.Fatalf("mount = %q, want %q", sec.Mount, vault.DefaultMount)
	}
	if sec.KVVersion != vault.DefaultKVVersion {
		t.Fatalf("kv_version = %d, want %d", sec.KVVersion, vault.DefaultKVVersion)
	}
	if sec.Timeout != vault.DefaultTimeout {
		t.Fatalf("timeout = %v, want %v", sec.Timeout, vault.DefaultTimeout)
	}
	if sec.WatchInterval != vault.DefaultWatchInterval {
		t.Fatalf("watch_interval = %v, want %v", sec.WatchInterval, vault.DefaultWatchInterval)
	}
}

func TestSectionExplicitValuesViaLoader(t *testing.T) {
	l, err := loadVault(t,
		config.Set("flecta.vault.addr", "http://127.0.0.1:8200"),
		config.Set("flecta.vault.path", "app"),
		config.Set("flecta.vault.mount", "kv"),
		config.Set("flecta.vault.kv_version", 1),
		config.Set("flecta.vault.timeout", "250ms"),
		config.Set("flecta.vault.watch_interval", "1m"),
	)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, _ := l.Value(reflect.TypeFor[vault.Section]())
	sec := v.(*vault.Section)
	if sec.Mount != "kv" || sec.KVVersion != 1 {
		t.Fatalf("mount/kv = %q/%d, want kv/1", sec.Mount, sec.KVVersion)
	}
	if sec.Timeout != 250*time.Millisecond || sec.WatchInterval != time.Minute {
		t.Fatalf("timeout/watch = %v/%v, want 250ms/1m", sec.Timeout, sec.WatchInterval)
	}
}

func TestSectionRequiredFields(t *testing.T) {
	_, err := loadVault(t)
	if err == nil {
		t.Fatal("want validation error")
	}
	for _, want := range []string{"flecta.vault.addr: required", "flecta.vault.path: required"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
}

func TestSectionKVVersionViaLoader(t *testing.T) {
	_, err := loadVault(t,
		config.Set("flecta.vault.addr", "https://vault:8200"),
		config.Set("flecta.vault.path", "app"),
		config.Set("flecta.vault.kv_version", 3),
	)
	if err == nil {
		t.Fatal("want validation error for kv_version 3")
	}
	if !strings.Contains(err.Error(), "flecta.vault.kv_version") {
		t.Fatalf("error %q does not mention flecta.vault.kv_version", err)
	}
}

func TestSectionTokenIsSecret(t *testing.T) {
	l, err := loadVault(t,
		config.Set("flecta.vault.addr", "https://vault:8200"),
		config.Set("flecta.vault.path", "app"),
		config.Set("flecta.vault.token", "s3cr3t-token"),
	)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var buf bytes.Buffer
	if err := l.Dump(&buf); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if strings.Contains(buf.String(), "s3cr3t-token") {
		t.Fatalf("token leaked into dump:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "[REDACTED]") {
		t.Fatalf("dump has no [REDACTED]:\n%s", buf.String())
	}
}
