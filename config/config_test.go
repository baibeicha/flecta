package config_test

import (
	"bytes"
	"context"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
)

type TLSSection struct {
	Cert string `json:"cert" default:"/etc/cert.pem"`
}

type HTTPSection struct {
	Addr        string        `json:"addr" default:":8080" validate:"required"`
	Port        int           `json:"port" default:"${FLECTA_TEST_PORT:8080}"`
	ReadTimeout time.Duration `json:"read_timeout" default:"5s" validate:"min=1s"`
	CORS        []string      `json:"cors" default:"*"`
	Password    config.Secret `json:"password" default:"${FLECTA_TEST_PASS:secret}"`
	Mode        string        `json:"mode" default:"$${literal}"`
	Nested      string        `json:"nested" default:"${DEF_A:${DEF_B:42}}"`
	TLS         *TLSSection   `json:"tls"`
}

type DBSection struct {
	DSN     string `json:"dsn" default:"${DATABASE_URL:postgres://localhost/app}"`
	MaxOpen int    `json:"max_open" validate:"required,min=1"`
}

type BadSection struct {
	Name string `json:"name" validate:"required"`
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func reg(t *testing.T, l *config.Loader, path string, typ reflect.Type) {
	t.Helper()
	if err := l.Register(config.Section{Path: path, Type: typ}); err != nil {
		t.Fatalf("register %s: %v", path, err)
	}
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadHTTP(t *testing.T, body string, opts ...config.Option) (*config.Loader, *HTTPSection) {
	t.Helper()
	dir := t.TempDir()
	base := write(t, dir, "config.json", body)
	all := append([]config.Option{config.WithFile(base)}, opts...)
	l := config.New(all...)
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l.Load(context.Background()))
	v, ok := l.Value(reflect.TypeFor[HTTPSection]())
	if !ok {
		t.Fatal("section not decoded")
	}
	return l, v.(*HTTPSection)
}

func TestDefaultsAndFile(t *testing.T) {
	_, h := loadHTTP(t, `{"flecta":{"http":{"addr":"127.0.0.1:9090"}}}`)

	if h.Addr != "127.0.0.1:9090" {
		t.Fatalf("addr: %q", h.Addr)
	}
	if h.ReadTimeout != 5*time.Second {
		t.Fatalf("duration default: %v", h.ReadTimeout)
	}
	if len(h.CORS) != 1 || h.CORS[0] != "*" {
		t.Fatalf("slice default: %v", h.CORS)
	}
	if h.TLS == nil || h.TLS.Cert != "/etc/cert.pem" {
		t.Fatalf("nested defaults: %+v", h.TLS)
	}
	if h.Mode != "${literal}" {
		t.Fatalf("escape: %q", h.Mode)
	}
	if h.Nested != "42" {
		t.Fatalf("nested default: %q", h.Nested)
	}
	if h.Port != 8080 {
		t.Fatalf("placeholder default: %d", h.Port)
	}
}

func TestEnvPriority(t *testing.T) {
	t.Setenv("FLECTA_TEST_PORT", "9999")
	t.Setenv("FLECTA_TEST_PASS", "topsecret")
	_, h := loadHTTP(t, `{"flecta":{"http":{}}}`)

	if h.Port != 9999 {
		t.Fatalf("env port: %d", h.Port)
	}
	if h.Password.Reveal() != "topsecret" {
		t.Fatalf("env secret: %q", h.Password.Reveal())
	}
}

func TestProfileAndOverride(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":":8080"}}}`)
	write(t, dir, "config.dev.json", `{"flecta":{"http":{"addr":":9090"}}}`)

	l := config.New(config.WithFile(base), config.WithProfile("dev"))
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l.Load(context.Background()))

	v, _ := l.Value(reflect.TypeFor[HTTPSection]())
	if v.(*HTTPSection).Addr != ":9090" {
		t.Fatalf("profile not applied: %q", v.(*HTTPSection).Addr)
	}

	l2 := config.New(config.WithFile(base), config.WithProfile("dev"), config.Set("flecta.http.addr", ":7070"))
	reg(t, l2, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l2.Load(context.Background()))
	v2, _ := l2.Value(reflect.TypeFor[HTTPSection]())
	if v2.(*HTTPSection).Addr != ":7070" {
		t.Fatalf("override not applied: %q", v2.(*HTTPSection).Addr)
	}
}

func TestStrictUnknownKey(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":":1","typo":true}}}`)
	l := config.New(config.WithFile(base))
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())

	err := l.Load(context.Background())
	if err == nil {
		t.Fatal("want strict error")
	}
	if !strings.Contains(err.Error(), "flecta.http.typo") {
		t.Fatalf("bad path in error: %v", err)
	}
}

func TestLenient(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":":1","typo":true}}}`)
	l := config.New(config.WithFile(base), config.Lenient())
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l.Load(context.Background()))
}

func TestAggregatedValidation(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"db":{},"bad":{}}}`)
	l := config.New(config.WithFile(base))
	reg(t, l, "flecta.db", reflect.TypeFor[DBSection]())
	reg(t, l, "flecta.bad", reflect.TypeFor[BadSection]())

	err := l.Load(context.Background())
	if err == nil {
		t.Fatal("want validation error")
	}
	if !strings.Contains(err.Error(), "flecta.db.max_open") || !strings.Contains(err.Error(), "flecta.bad.name") {
		t.Fatalf("not aggregated: %v", err)
	}
}

func TestUnresolvedPlaceholder(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":"${NOPE_MISSING}"}}}`)
	l := config.New(config.WithFile(base))
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())

	err := l.Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unresolved placeholder") {
		t.Fatalf("want unresolved placeholder, got %v", err)
	}
}

func TestPlaceholderFromPath(t *testing.T) {
	_, h := loadHTTP(t, `{"flecta":{"http":{"addr":":8081","nested":"${flecta.http.addr}"}}}`)
	if h.Nested != ":8081" {
		t.Fatalf("path placeholder: %q", h.Nested)
	}
}

func TestProps(t *testing.T) {
	l, _ := loadHTTP(t, `{"flecta":{"http":{"addr":":8082"}}}`)
	p := l.Props()

	addr, err := p.Get[string]("flecta.http.addr")
	must(t, err)
	if addr != ":8082" {
		t.Fatalf("props addr: %q", addr)
	}

	port, err := p.Get[int]("flecta.http.port")
	must(t, err)
	if port != 8080 {
		t.Fatalf("props port: %d", port)
	}

	got, err := p.GetOr("flecta.http.missing", "def")
	must(t, err)
	if got != "def" {
		t.Fatalf("GetOr: %q", got)
	}

	if !p.Has("flecta.http.addr") || p.Has("flecta.http.nope") {
		t.Fatal("Has broken")
	}

	sub := p.Sub("flecta.http")
	subAddr, err := sub.Get[string]("addr")
	must(t, err)
	if subAddr != ":8082" {
		t.Fatalf("Sub: %q", subAddr)
	}

	var h HTTPSection
	must(t, p.Bind("flecta.http", &h))
	if h.Addr != ":8082" {
		t.Fatalf("Bind: %+v", h)
	}

	if len(p.Keys("flecta.http")) == 0 {
		t.Fatal("Keys empty")
	}
}

func TestDumpMasksSecrets(t *testing.T) {
	l, _ := loadHTTP(t, `{"flecta":{"http":{"addr":":8083"}}}`)
	var buf bytes.Buffer
	must(t, l.Dump(&buf))
	out := buf.String()

	if strings.Contains(out, "secret") {
		t.Fatalf("secret leaked:\n%s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("no mask:\n%s", out)
	}
	if !strings.Contains(out, ":8083") {
		t.Fatalf("value missing:\n%s", out)
	}
}

func TestWriteExample(t *testing.T) {
	l, _ := loadHTTP(t, `{"flecta":{"http":{}}}`)
	var buf bytes.Buffer
	must(t, l.WriteExample(&buf))
	out := buf.String()

	if !strings.Contains(out, `"addr"`) {
		t.Fatalf("example without addr:\n%s", out)
	}
	if strings.Contains(out, "secret") {
		t.Fatalf("example leaks secret:\n%s", out)
	}
}

func TestSecretMasking(t *testing.T) {
	s := config.Secret("hunter2")

	if got := s.String(); got != "[REDACTED]" {
		t.Fatalf("String: %q", got)
	}
	if got := s.Reveal(); got != "hunter2" {
		t.Fatalf("Reveal: %q", got)
	}
	if got := s.LogValue().String(); got != "[REDACTED]" {
		t.Fatalf("LogValue: %q", got)
	}
	raw, err := s.MarshalJSON()
	must(t, err)
	if string(raw) != `"[REDACTED]"` {
		t.Fatalf("MarshalJSON: %s", raw)
	}
}

func TestResolveValue(t *testing.T) {
	l, _ := loadHTTP(t, `{"flecta":{"http":{}}}`)
	v, err := l.ResolveValue("${flecta.http.addr:8085}", reflect.TypeFor[string]())
	must(t, err)
	if v.String() != ":8080" {
		t.Fatalf("resolve value: %q", v.String())
	}
}

func TestDuplicateSection(t *testing.T) {
	l := config.New()
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	err := l.Register(config.Section{Path: "flecta.http", Type: reflect.TypeFor[DBSection]()})
	if err == nil {
		t.Fatal("want duplicate error")
	}
}

type TextType struct{ V string }

func (t *TextType) UnmarshalText(b []byte) error {
	t.V = "text:" + string(b)
	return nil
}

type TypesSection struct {
	Addr   netip.Addr        `json:"addr" default:"127.0.0.1"`
	URL    url.URL           `json:"url" default:"https://example.com/x"`
	Custom TextType          `json:"custom" default:"abc"`
	Tags   map[string]string `json:"tags"`
}

func TestCodecTypes(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"types":{"tags":{"a":"b"}}}}`)
	l := config.New(config.WithFile(base))
	reg(t, l, "flecta.types", reflect.TypeFor[TypesSection]())
	must(t, l.Load(context.Background()))

	v, ok := l.Value(reflect.TypeFor[TypesSection]())
	if !ok {
		t.Fatal("section missing")
	}
	ts := v.(*TypesSection)
	if ts.Addr.String() != "127.0.0.1" {
		t.Fatalf("netip: %v", ts.Addr)
	}
	if ts.URL.String() != "https://example.com/x" {
		t.Fatalf("url: %v", ts.URL)
	}
	if ts.Custom.V != "text:abc" {
		t.Fatalf("text unmarshaler: %q", ts.Custom.V)
	}
	if ts.Tags["a"] != "b" {
		t.Fatalf("map: %v", ts.Tags)
	}
}

type rawDecoder struct{}

func (rawDecoder) Name() string { return "raw" }

func (rawDecoder) Decode([]byte) (any, error) {
	return map[string]any{
		"flecta": map[string]any{"http": map[string]any{"addr": ":1234"}},
	}, nil
}

func TestCustomDecoder(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, "config.raw", "ignored")
	l := config.New(config.WithFile(path), config.WithDecoder("raw", rawDecoder{}))
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l.Load(context.Background()))

	v, _ := l.Value(reflect.TypeFor[HTTPSection]())
	if v.(*HTTPSection).Addr != ":1234" {
		t.Fatalf("decoder not used: %q", v.(*HTTPSection).Addr)
	}
}
