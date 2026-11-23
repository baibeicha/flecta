package audit

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/web"
)

// resetAuditRegistry возвращает глобальный реестр flecta и страж Enable в
// исходное состояние: тесты не должны зависеть друг от друга и от -count=2.
func resetAuditRegistry(t *testing.T) {
	t.Helper()
	reset := func() {
		flecta.ResetRegistry()
		enableOnce = sync.Once{}
	}
	reset()
	t.Cleanup(reset)
}

func TestEnableBuild(t *testing.T) {
	resetAuditRegistry(t)
	Enable()
	Enable() // повторная регистрация дала бы дубликаты компонентов

	sink := &captureSink{}
	app := flecta.New(
		flecta.WithLogger(slog.New(slog.DiscardHandler)),
		flecta.Value[*captureSink](sink),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	section, err := app.Container().Resolve[*Section]()
	if err != nil {
		t.Fatalf("resolve section: %v", err)
	}
	if section.Enabled {
		t.Fatal("audit must be disabled by default")
	}
	if section.Topic != DefaultTopic {
		t.Fatalf("topic = %q, want %q", section.Topic, DefaultTopic)
	}
	if len(section.SkipPaths) != 0 {
		t.Fatalf("skip paths = %v, want empty", section.SkipPaths)
	}

	logger, err := app.Container().Resolve[*Logger]()
	if err != nil {
		t.Fatalf("resolve logger: %v", err)
	}
	if logger == nil {
		t.Fatal("resolved nil *Logger")
	}
	if err := logger.Log(ctx, Event{Action: "probe", Result: ResultSuccess}); err != nil {
		t.Fatalf("log: %v", err)
	}
	if sink.len() != 1 {
		t.Fatalf("events = %d, want 1 (Logger must use the Sink from the graph)", sink.len())
	}
	ev := sink.last()
	if ev.Action != "probe" || ev.Result != ResultSuccess || ev.Time.IsZero() {
		t.Fatalf("event = %+v", ev)
	}
}

func TestEnableMiddlewareAndBrokerSink(t *testing.T) {
	resetAuditRegistry(t)
	Enable()

	ctx := context.Background()
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(context.Background()) })

	msgs := make(chan broker.Message, 2)
	sub, err := mem.Subscribe(ctx, "security.audit", "enable-test", func(_ context.Context, m broker.Message) error {
		msgs <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	app := flecta.New(
		flecta.WithLogger(slog.New(slog.DiscardHandler)),
		flecta.Value[*broker.Memory](mem),
		flecta.Set("flecta.audit.enabled", true),
		flecta.Set("flecta.audit.topic", "security.audit"),
		flecta.Set("flecta.audit.skip_paths", []string{"/health"}),
	)
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	section, err := app.Container().Resolve[*Section]()
	if err != nil {
		t.Fatalf("resolve section: %v", err)
	}
	if !section.Enabled || section.Topic != "security.audit" {
		t.Fatalf("section = %+v", section)
	}
	if len(section.SkipPaths) != 1 || section.SkipPaths[0] != "/health" {
		t.Fatalf("skip paths = %v", section.SkipPaths)
	}

	providers, err := app.Container().ResolveAll[web.MiddlewareProvider]()
	if err != nil {
		t.Fatalf("resolve middleware providers: %v", err)
	}
	if len(providers) != 1 {
		t.Fatalf("middleware providers = %d, want 1", len(providers))
	}
	handler := providers[0].Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newAuditRequest(t, http.MethodGet, "/orders"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var msg broker.Message
	select {
	case msg = <-msgs:
	case <-time.After(2 * time.Second):
		t.Fatal("middleware did not publish an audit event")
	}
	if msg.Topic != "security.audit" {
		t.Fatalf("topic = %q, want security.audit", msg.Topic)
	}
	if got := msg.Headers["content-type"]; got != "application/json" {
		t.Fatalf("content-type = %q", got)
	}

	var ev Event
	if err := jsonv2.Unmarshal(msg.Body, &ev); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if ev.Action != DefaultAction || ev.Resource != "/orders" || ev.Result != ResultSuccess {
		t.Fatalf("event = %+v", ev)
	}
	if ev.RequestID != "req-42" || ev.IP != "198.51.100.9" {
		t.Fatalf("event context = %+v", ev)
	}

	// /health пропущен: новых сообщений нет.
	handler.ServeHTTP(httptest.NewRecorder(), newAuditRequest(t, http.MethodGet, "/health"))
	select {
	case m := <-msgs:
		t.Fatalf("skipped path published an event: %+v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestEnableExplicitSinkWinsOverBroker(t *testing.T) {
	resetAuditRegistry(t)
	Enable()

	ctx := context.Background()
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(context.Background()) })
	msgs := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, DefaultTopic, "enable-test", func(_ context.Context, m broker.Message) error {
		msgs <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	sink := &captureSink{}
	app := flecta.New(
		flecta.WithLogger(slog.New(slog.DiscardHandler)),
		flecta.Value[*captureSink](sink),
		flecta.Value[*broker.Memory](mem),
		flecta.Set("flecta.audit.enabled", true),
	)
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	logger, err := app.Container().Resolve[*Logger]()
	if err != nil {
		t.Fatalf("resolve logger: %v", err)
	}
	if err := logger.Log(ctx, Event{Action: "probe", Result: ResultSuccess}); err != nil {
		t.Fatalf("log: %v", err)
	}
	if sink.len() != 1 {
		t.Fatalf("explicit sink calls = %d, want 1", sink.len())
	}

	select {
	case m := <-msgs:
		t.Fatalf("broker must not be used when an explicit Sink is registered: %+v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestEnableFailsWithoutSink(t *testing.T) {
	resetAuditRegistry(t)
	Enable()

	app := flecta.New(
		flecta.WithLogger(slog.New(slog.DiscardHandler)),
		flecta.Set("flecta.audit.enabled", true),
	)
	err := app.Build(context.Background())
	if err == nil {
		_ = app.Close(context.Background())
		t.Fatal("build must fail when audit is enabled without a Sink")
	}
	if !strings.Contains(err.Error(), "audit: enabled") {
		t.Fatalf("err = %v, want audit configuration error", err)
	}
	_ = app.Close(context.Background())
}

func TestEnableDisabledWithoutSink(t *testing.T) {
	resetAuditRegistry(t)
	Enable()

	app := flecta.New(flecta.WithLogger(slog.New(slog.DiscardHandler)))
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	logger, err := app.Container().Resolve[*Logger]()
	if err != nil {
		t.Fatalf("resolve logger: %v", err)
	}
	if err := logger.Log(ctx, Event{Action: "probe"}); !errors.Is(err, errNoSink) {
		t.Fatalf("err = %v, want errNoSink", err)
	}
}
