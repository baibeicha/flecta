package consul_test

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/consul"
)

// loadConsul прогоняет секцию flecta.consul через config.Loader.
func loadConsul(t *testing.T, opts ...config.Option) (*config.Loader, error) {
	t.Helper()
	t.Setenv("FLECTA_CONFIG", "")
	l := config.New(opts...)
	if err := l.Register(config.Section{Path: "flecta.consul", Type: reflect.TypeFor[consul.Section]()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	return l, l.Load(context.Background())
}

func TestSectionDefaultsViaLoader(t *testing.T) {
	l, err := loadConsul(t)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := l.Value(reflect.TypeFor[consul.Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	sec, ok := v.(*consul.Section)
	if !ok {
		t.Fatalf("section type = %T, want *consul.Section", v)
	}
	if sec.Addr != consul.DefaultAddr {
		t.Fatalf("addr = %q, want %q", sec.Addr, consul.DefaultAddr)
	}
	if sec.Prefix != consul.DefaultPrefix {
		t.Fatalf("prefix = %q, want %q", sec.Prefix, consul.DefaultPrefix)
	}
	if sec.Timeout != consul.DefaultTimeout {
		t.Fatalf("timeout = %v, want %v", sec.Timeout, consul.DefaultTimeout)
	}
	if sec.Token != "" {
		t.Fatalf("token = %q, want empty", sec.Token.Reveal())
	}
	if sec.Datacenter != "" {
		t.Fatalf("datacenter = %q, want empty", sec.Datacenter)
	}

	if consul.DefaultAddr != "http://127.0.0.1:8500" {
		t.Fatalf("DefaultAddr = %q", consul.DefaultAddr)
	}
	if consul.DefaultPrefix != "flecta" {
		t.Fatalf("DefaultPrefix = %q", consul.DefaultPrefix)
	}
	if consul.DefaultTimeout != 5*time.Second {
		t.Fatalf("DefaultTimeout = %v", consul.DefaultTimeout)
	}
}

func TestSectionExplicitValuesViaLoader(t *testing.T) {
	l, err := loadConsul(t,
		config.Set("flecta.consul.addr", "https://consul:8501"),
		config.Set("flecta.consul.token", "tok-1"),
		config.Set("flecta.consul.prefix", "apps"),
		config.Set("flecta.consul.datacenter", "dc1"),
		config.Set("flecta.consul.timeout", "250ms"),
	)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, _ := l.Value(reflect.TypeFor[consul.Section]())
	sec := v.(*consul.Section)
	if sec.Addr != "https://consul:8501" || sec.Prefix != "apps" || sec.Datacenter != "dc1" {
		t.Fatalf("addr/prefix/dc = %q/%q/%q", sec.Addr, sec.Prefix, sec.Datacenter)
	}
	if sec.Token.Reveal() != "tok-1" {
		t.Fatalf("token = %q, want tok-1", sec.Token.Reveal())
	}
	if sec.Timeout != 250*time.Millisecond {
		t.Fatalf("timeout = %v, want 250ms", sec.Timeout)
	}
}

func TestSectionTokenIsSecret(t *testing.T) {
	l, err := loadConsul(t,
		config.Set("flecta.consul.addr", "http://127.0.0.1:8500"),
		config.Set("flecta.consul.token", "s3cr3t-token"),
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
