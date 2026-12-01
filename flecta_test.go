package flecta_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/log"
)

type TestSection struct {
	Addr   string        `json:"addr" default:":8080"`
	Debug  bool          `json:"debug" default:"${DEBUG:false}"`
	Token  config.Secret `json:"token" default:"tok"`
	Window time.Duration `json:"window" default:"3s"`
}

type UserCreated struct{ ID string }

type tracker struct {
	mu     sync.Mutex
	events []string
}

func (t *tracker) add(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, s)
}

func (t *tracker) list() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.events...)
}

type DB struct {
	tr *tracker
}

func (d *DB) Init(context.Context) error {
	d.tr.add("init:db")
	return nil
}

func (d *DB) Shutdown(context.Context) error {
	d.tr.add("stop:db")
	return nil
}

type Server struct {
	Addr   string        `value:"${flecta.test.addr}"`
	Token  config.Secret `value:"${flecta.test.token}"`
	Window time.Duration `value:"${flecta.test.window}"`
	DB     *DB           `inject:""`
	tr     *tracker
}

func (s *Server) Init(context.Context) error {
	s.tr.add("init:server")
	return nil
}

func (s *Server) Shutdown(context.Context) error {
	s.tr.add("stop:server")
	return nil
}

type Billing struct {
	mu  sync.Mutex
	got []string
}

func (b *Billing) Handle(_ context.Context, e *UserCreated) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got = append(b.got, e.ID)
	return nil
}

func (b *Billing) received() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.got...)
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAppEndToEnd(t *testing.T) {
	path := writeConfig(t, `{"flecta":{"test":{"addr":":9090"}}}`)
	tr := &tracker{}

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.Config[TestSection](),
		flecta.Of(func() *DB { tr.add("new:db"); return &DB{tr: tr} }),
		flecta.Of(func(db *DB) *Server {
			tr.add("new:server")
			return &Server{DB: db, tr: tr}
		}),
		flecta.Of(func() *Billing { return &Billing{} }),
	)

	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}

	srv, err := app.Container().Resolve[*Server]()
	if err != nil {
		t.Fatalf("resolve server: %v", err)
	}
	if srv.Addr != ":9090" {
		t.Fatalf("value tag addr: %q", srv.Addr)
	}
	if srv.DB == nil {
		t.Fatal("inject tag db: nil")
	}
	if srv.Token.Reveal() != "tok" {
		t.Fatalf("value tag secret: %q", srv.Token.Reveal())
	}
	if srv.Window != 3*time.Second {
		t.Fatalf("value tag duration: %v", srv.Window)
	}

	em, err := app.Container().Resolve[events.Emitter]()
	if err != nil {
		t.Fatalf("resolve emitter: %v", err)
	}
	if err := events.Emit(ctx, em, &UserCreated{ID: "u1"}); err != nil {
		t.Fatalf("emit: %v", err)
	}

	billing, err := app.Container().Resolve[*Billing]()
	if err != nil {
		t.Fatalf("resolve billing: %v", err)
	}
	got := billing.received()
	if len(got) != 1 || got[0] != "u1" {
		t.Fatalf("listener not called: %v", got)
	}

	order := tr.list()
	want := []string{"new:db", "new:server", "init:db", "init:server"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("init order: %v, want %v", order, want)
	}

	if err := app.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	order = tr.list()
	want = append(want, "stop:server", "stop:db")
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("shutdown order: %v, want %v", order, want)
	}
}

type Clock struct{ now time.Time }

func (c *Clock) Now() time.Time { return c.now }

func TestMockOverride(t *testing.T) {
	path := writeConfig(t, `{"flecta":{"test":{}}}`)

	type repo struct{ name string }
	newReal := func() *repo { return &repo{name: "real"} }
	newFake := func() *repo { return &repo{name: "fake"} }

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.Config[TestSection](),
		flecta.Of(newReal),
		flecta.Mock(newFake),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	got, err := app.Container().Resolve[*repo]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.name != "fake" {
		t.Fatalf("mock not applied: %q", got.name)
	}
}

func TestBuildMissingDependency(t *testing.T) {
	path := writeConfig(t, `{"flecta":{"test":{}}}`)
	calls := 0

	type needs interface{ Do() }

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.Config[TestSection](),
		flecta.Of(func() *DB { calls++; return &DB{tr: &tracker{}} }),
		flecta.Of(func(n needs) *Server { return &Server{} }),
	)

	err := app.Build(context.Background())
	if err == nil {
		t.Fatal("want build error")
	}
	if !errors.Is(err, di.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("constructor must not run before validation: %d", calls)
	}
}

func TestWriteExampleFromRegistry(t *testing.T) {
	flecta.Use(flecta.Config[TestSection]())
	defer flecta.ResetRegistry()

	var buf bytes.Buffer
	if err := flecta.WriteExample(&buf); err != nil {
		t.Fatalf("example: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `"addr"`) {
		t.Fatalf("example without section:\n%s", out)
	}
	if strings.Contains(out, `"token": "tok"`) || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("example leaks secret:\n%s", out)
	}
}

type HTTPSection struct {
	Addr string `json:"addr"`
}

type DBConfig struct {
	DSN string `json:"dsn"`
}

func TestModuleNameConvention(t *testing.T) {
	flecta.Use(flecta.Config[HTTPSection](), flecta.Config[DBConfig]())
	defer flecta.ResetRegistry()

	var buf bytes.Buffer
	if err := flecta.WriteExample(&buf); err != nil {
		t.Fatalf("example: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `"http"`) || !strings.Contains(out, `"db"`) {
		t.Fatalf("module names not derived:\n%s", out)
	}
}

func TestProfileAndSetThroughFacade(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.json")
	profile := filepath.Join(dir, "config.dev.json")
	if err := os.WriteFile(base, []byte(`{"flecta":{"test":{"addr":":8000"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte(`{"flecta":{"test":{"addr":":8001"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	app := flecta.New(
		flecta.WithConfig(base),
		flecta.WithProfile("dev"),
		flecta.Config[TestSection](),
	)

	// Set идёт последним слоем и перекрывает профиль.
	app2 := flecta.New(
		flecta.WithConfig(base),
		flecta.WithProfile("dev"),
		flecta.Set("flecta.test.addr", ":8002"),
		flecta.Config[TestSection](),
	)

	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	srv, err := app.Container().Resolve[*TestSection]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if srv.Addr != ":8001" {
		t.Fatalf("profile: %q", srv.Addr)
	}

	if err := app2.Build(ctx); err != nil {
		t.Fatalf("build2: %v", err)
	}
	defer func() { _ = app2.Close(ctx) }()
	sec2, err := app2.Container().Resolve[*TestSection]()
	if err != nil {
		t.Fatalf("resolve2: %v", err)
	}
	if sec2.Addr != ":8002" {
		t.Fatalf("set: %q", sec2.Addr)
	}
}

func TestLogSectionConfiguresDefaultLogger(t *testing.T) {
	path := writeConfig(t, `{"flecta":{"log":{"level":"debug","format":"text"}}}`)

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.Config[log.LogSection](),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		t.Fatal("log section did not configure the default logger")
	}
	if _, err := app.Container().Resolve[*slog.Logger](); err != nil {
		t.Fatalf("logger not in graph: %v", err)
	}
}

func TestMockPatch(t *testing.T) {
	app := flecta.New(
		flecta.Of(func() *Clock { return &Clock{} }),
		flecta.Mock(func(c *Clock) { c.now = time.Unix(7, 0) }),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	c, err := app.Container().Resolve[*Clock]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if c.now.Unix() != 7 {
		t.Fatalf("patch not applied: %v", c.now)
	}
}

func TestDecorateThroughFacade(t *testing.T) {
	app := flecta.New(
		flecta.Of(func() *Clock { return &Clock{} }),
		flecta.Decorate(func(c *Clock) *Clock {
			c.now = time.Unix(42, 0)
			return c
		}),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	c, err := app.Container().Resolve[*Clock]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if c.now.Unix() != 42 {
		t.Fatalf("decorator not applied: %v", c.now)
	}
}

func TestMockPatchWrappedByDecorate(t *testing.T) {
	app := flecta.New(
		flecta.Of(func() *Clock { return &Clock{} }),
		flecta.Decorate(func(c *Clock) *Clock { c.now = c.now.Add(time.Hour); return c }),
		flecta.Mock(func(c *Clock) { c.now = time.Unix(0, 0) }),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	c, err := app.Container().Resolve[*Clock]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	// Mock применяется после Decorate: 0 + 1h
	if c.now.Unix() != 3600 {
		t.Fatalf("order broken: %v", c.now)
	}
}

type ReqState struct{ N int }

func TestScopedThroughFacade(t *testing.T) {
	app := flecta.New(flecta.Of(func() *ReqState { return &ReqState{} }, flecta.Scoped()))
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	s1 := app.NewScope(ctx)
	defer func() { _ = s1.Close(ctx) }()
	s2 := app.NewScope(ctx)
	defer func() { _ = s2.Close(ctx) }()

	a, err := s1.Resolve[*ReqState]()
	if err != nil {
		t.Fatalf("scope1: %v", err)
	}
	a.N = 5

	b, err := s2.Resolve[*ReqState]()
	if err != nil {
		t.Fatalf("scope2: %v", err)
	}
	if b.N != 0 {
		t.Fatalf("scopes share state: %d", b.N)
	}

	if _, err := app.Container().Resolve[*ReqState](); !errors.Is(err, di.ErrScopedLookup) {
		t.Fatalf("want ErrScopedLookup, got %v", err)
	}
}

func TestBuildIdempotentAndClose(t *testing.T) {
	path := writeConfig(t, `{"flecta":{"test":{}}}`)
	app := flecta.New(flecta.WithConfig(path), flecta.Config[TestSection]())

	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := app.Build(ctx); err != nil {
		t.Fatalf("second build: %v", err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestModuleAndUseOnce(t *testing.T) {
	flecta.ResetRegistry()
	t.Cleanup(flecta.ResetRegistry)

	mod := flecta.Module(
		flecta.Config[TestSection](),
		func() *Billing { return &Billing{} },
	)

	// App built directly with Module leaves global registry untouched.
	app := flecta.New(mod)
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("build module: %v", err)
	}
	if _, err := app.Container().Resolve[*Billing](); err != nil {
		t.Fatalf("resolve from module: %v", err)
	}
	var buf bytes.Buffer
	if err := app.WriteExample(&buf); err != nil || !strings.Contains(buf.String(), `"addr"`) {
		t.Fatalf("app.WriteExample failed: err=%v out=%s", err, buf.String())
	}
	_ = app.Close(context.Background())

	// UseOnce deduplicates until ResetRegistry, then registers again.
	type key struct{}
	flecta.UseOnce(key{}, mod)
	flecta.UseOnce(key{}, mod)
	app2 := flecta.New()
	if err := app2.Build(context.Background()); err != nil {
		t.Fatalf("build UseOnce: %v", err)
	}
	_ = app2.Close(context.Background())

	flecta.ResetRegistry()
	flecta.UseOnce(key{}, mod)
	app3 := flecta.New()
	if err := app3.Build(context.Background()); err != nil {
		t.Fatalf("build UseOnce after ResetRegistry: %v", err)
	}
	_ = app3.Close(context.Background())
}

func TestCustomEventBusOverride(t *testing.T) {
	custom := events.New()
	app := flecta.New(
		flecta.Value(custom),
		flecta.Of(func() *Billing { return &Billing{} }),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build with custom *events.Bus: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	em, err := app.Container().Resolve[events.Emitter]()
	if err != nil {
		t.Fatalf("resolve Emitter: %v", err)
	}
	if err := events.Emit(ctx, em, &UserCreated{ID: "u-custom"}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	billing, err := app.Container().Resolve[*Billing]()
	if err != nil {
		t.Fatalf("resolve Billing: %v", err)
	}
	if got := billing.received(); len(got) != 1 || got[0] != "u-custom" {
		t.Fatalf("custom bus listener not called: %v", got)
	}
}
