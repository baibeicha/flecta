package grpc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	authjwt "github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/di"
	fgrpc "github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/web"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

// ─── тестовый сервис без protoc ───────────────────────────────────────────

type echoAPI interface{}

func echoMethod(name string, fn func(ctx context.Context, in *emptypb.Empty) (*wrapperspb.StringValue, error)) grpc.MethodDesc {
	full := "/test.Echo/" + name
	return grpc.MethodDesc{
		MethodName: name,
		Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(emptypb.Empty)
			if err := dec(in); err != nil {
				return nil, err
			}
			if interceptor == nil {
				return fn(ctx, in)
			}
			info := &grpc.UnaryServerInfo{Server: srv, FullMethod: full}
			handler := func(ctx context.Context, req any) (any, error) {
				return fn(ctx, req.(*emptypb.Empty))
			}
			return interceptor(ctx, in, info, handler)
		},
	}
}

func echoDesc(methods ...grpc.MethodDesc) *grpc.ServiceDesc {
	return &grpc.ServiceDesc{
		ServiceName: "test.Echo",
		HandlerType: (*echoAPI)(nil),
		Methods:     methods,
		Metadata:    "echo.proto",
	}
}

type descRoutable struct {
	desc *grpc.ServiceDesc
	impl any
}

func (r descRoutable) Register(s *grpc.Server) { s.RegisterService(r.desc, r.impl) }

type healthRoutable struct{ srv *health.Server }

func (h healthRoutable) Register(s *grpc.Server) { healthpb.RegisterHealthServer(s, h.srv) }

func newContainer(t *testing.T, values ...any) *di.Container {
	t.Helper()
	c := di.New()
	for _, v := range values {
		if err := c.Provide(di.Provider{Value: v}); err != nil {
			t.Fatalf("provide: %v", err)
		}
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	return c
}

func startServer(t *testing.T, c *di.Container, cfg *fgrpc.Section, l *slog.Logger, opts ...fgrpc.Option) *fgrpc.Server {
	t.Helper()
	srv := fgrpc.NewServerWithOptions(c, cfg, l, opts...)
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func newManager(t *testing.T, clients map[string]fgrpc.ClientConfig) *fgrpc.Manager {
	t.Helper()
	m, err := fgrpc.NewManager(&fgrpc.Section{Clients: clients})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func plainClient(addr string, timeout time.Duration) fgrpc.ClientConfig {
	return fgrpc.ClientConfig{Addr: addr, Timeout: timeout, Insecure: true, AllowPlaintext: true}
}

func invoke(ctx context.Context, t *testing.T, conn *grpc.ClientConn, method string, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	t.Helper()
	out := new(wrapperspb.StringValue)
	err := conn.Invoke(ctx, method, &emptypb.Empty{}, out, opts...)
	return out, err
}

// ─── health и reflection ─────────────────────────────────────────────────

func TestHealthServiceViaRoutable(t *testing.T) {
	c := newContainer(t, healthRoutable{srv: health.NewServer()})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	if _, ok := srv.GRPC().GetServiceInfo()["grpc.health.v1.Health"]; !ok {
		t.Fatal("health service is not registered")
	}

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	resp, err := healthpb.NewHealthClient(conn).Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health check: %v", err)
	}
	if resp.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", resp.Status)
	}
}

func TestBuiltinHealthAndReflectionFlags(t *testing.T) {
	c := newContainer(t)

	on := startServer(t, c, &fgrpc.Section{
		Addr:       "127.0.0.1:0",
		Insecure:   true,
		Health:     true,
		Reflection: true,
	}, discardLogger())
	services := on.GRPC().GetServiceInfo()
	if _, ok := services["grpc.health.v1.Health"]; !ok {
		t.Fatalf("health service missing: %v", keys(services))
	}
	if !hasService(services, "reflection") {
		t.Fatalf("reflection service missing: %v", keys(services))
	}

	off := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	services = off.GRPC().GetServiceInfo()
	if _, ok := services["grpc.health.v1.Health"]; ok {
		t.Fatal("health must be disabled")
	}
	if hasService(services, "reflection") {
		t.Fatal("reflection must be disabled")
	}
}

func keys(m map[string]grpc.ServiceInfo) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func hasService(m map[string]grpc.ServiceInfo, substr string) bool {
	for k := range m {
		if strings.Contains(k, substr) {
			return true
		}
	}
	return false
}

// ─── recover ─────────────────────────────────────────────────────────────

func TestRecoverInterceptor(t *testing.T) {
	desc := echoDesc(
		echoMethod("Boom", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
			panic("kaboom")
		}),
		echoMethod("Ping", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
			return wrapperspb.String("pong"), nil
		}),
	)
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	if _, err := invoke(context.Background(), t, conn, "/test.Echo/Boom"); status.Code(err) != codes.Internal {
		t.Fatalf("panic code = %v, want Internal (err=%v)", status.Code(err), err)
	}

	// Сервер должен остаться работоспособным после паники.
	resp, err := invoke(context.Background(), t, conn, "/test.Echo/Ping")
	if err != nil {
		t.Fatalf("ping after panic: %v", err)
	}
	if resp.GetValue() != "pong" {
		t.Fatalf("ping = %q", resp.GetValue())
	}
}

// ─── request-id, логи, метрики ───────────────────────────────────────────

type eventSink struct {
	mu     sync.Mutex
	events []fgrpc.Event
}

func (s *eventSink) Observe(_ context.Context, ev fgrpc.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func (s *eventSink) snapshot() []fgrpc.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]fgrpc.Event(nil), s.events...)
}

func TestRequestIDLoggingAndMetrics(t *testing.T) {
	fgrpc.ResetObservers()
	t.Cleanup(fgrpc.ResetObservers)
	sink := &eventSink{}
	fgrpc.RegisterObserver(sink)

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	desc := echoDesc(echoMethod("WhoAmI", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
		return wrapperspb.String(fgrpc.RequestIDFrom(ctx)), nil
	}))
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, logger)

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	var header metadata.MD
	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-request-id", "rid-42")
	resp, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI", grpc.Header(&header))
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if resp.GetValue() != "rid-42" {
		t.Fatalf("handler request-id = %q", resp.GetValue())
	}
	if got := header.Get("x-request-id"); len(got) == 0 || got[0] != "rid-42" {
		t.Fatalf("response request-id = %v", got)
	}

	// Без входящего идентификатора сервер генерирует свой.
	resp, err = invoke(context.Background(), t, conn, "/test.Echo/WhoAmI")
	if err != nil {
		t.Fatalf("invoke without id: %v", err)
	}
	if resp.GetValue() == "" {
		t.Fatal("generated request-id is empty")
	}

	events := sink.snapshot()
	if len(events) < 3 {
		t.Fatalf("events = %d, want >= 3 (server+client for two calls)", len(events))
	}
	var okEvents int
	for _, ev := range events {
		if ev.Method != "/test.Echo/WhoAmI" {
			t.Fatalf("unexpected event method %q", ev.Method)
		}
		if ev.Code == codes.OK {
			okEvents++
		}
		if ev.Duration < 0 {
			t.Fatalf("negative duration: %v", ev.Duration)
		}
	}
	if okEvents < 3 {
		t.Fatalf("OK events = %d, want >= 3", okEvents)
	}

	text := logs.String()
	if !strings.Contains(text, "method=/test.Echo/WhoAmI") {
		t.Fatalf("access log has no method: %s", text)
	}
	if !strings.Contains(text, "code=OK") {
		t.Fatalf("access log has no code: %s", text)
	}
	if !strings.Contains(text, "request_id=rid-42") {
		t.Fatalf("access log has no request_id: %s", text)
	}
	if !strings.Contains(text, "duration=") {
		t.Fatalf("access log has no duration: %s", text)
	}
}

// ─── auth ────────────────────────────────────────────────────────────────

func principalMethod() grpc.MethodDesc {
	return echoMethod("WhoAmI", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
		p, ok := fgrpc.PrincipalFrom(ctx)
		subject := ""
		if ok {
			subject = p.Subject
		}
		return wrapperspb.String(fmt.Sprintf("%s|%v", subject, web.Scope(ctx) != nil)), nil
	})
}

func TestAuthInterceptor(t *testing.T) {
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	verify := func(_ context.Context, token string) (*auth.Principal, error) {
		if token != "good" {
			return nil, errors.New("bad token")
		}
		return &auth.Principal{Subject: "alice", Expires: expires}, nil
	}
	desc := echoDesc(principalMethod())
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger(), fgrpc.WithVerifier(verify))

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	if _, err := invoke(context.Background(), t, conn, "/test.Echo/WhoAmI"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("missing token code = %v, want Unauthenticated", status.Code(err))
	}

	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer bad")
	if _, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("bad token code = %v, want Unauthenticated", status.Code(err))
	}

	ctx = metadata.AppendToOutgoingContext(context.Background(), "authorization", "bearer good")
	resp, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI")
	if err != nil {
		t.Fatalf("auth invoke: %v", err)
	}
	// Контейнер есть, поэтому auth-интерсептор создаёт scope; Principal
	// публикуется в web-контекст.
	if got := resp.GetValue(); got != "alice|true" {
		t.Fatalf("handler got %q, want alice|true", got)
	}
}

func TestAuthInterceptorDisabledByDefault(t *testing.T) {
	desc := echoDesc(principalMethod())
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	resp, err := invoke(context.Background(), t, conn, "/test.Echo/WhoAmI")
	if err != nil {
		t.Fatalf("invoke without auth: %v", err)
	}
	if got := resp.GetValue(); got != "|false" {
		t.Fatalf("handler got %q, want no principal/scope", got)
	}
}

func TestTokenPropagation(t *testing.T) {
	desc := echoDesc(echoMethod("Authz", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		return wrapperspb.String(strings.Join(md.Get("authorization"), ",")), nil
	}))
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	m.SetTokenSource(func(context.Context) string { return "tok-123" })
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	resp, err := invoke(context.Background(), t, conn, "/test.Echo/Authz")
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if got := resp.GetValue(); got != "Bearer tok-123" {
		t.Fatalf("authorization = %q, want Bearer tok-123", got)
	}

	// Явно заданный вызывающей стороной заголовок не перезаписывается.
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer manual")
	resp, err = invoke(ctx, t, conn, "/test.Echo/Authz")
	if err != nil {
		t.Fatalf("invoke manual: %v", err)
	}
	if got := resp.GetValue(); got != "Bearer manual" {
		t.Fatalf("authorization = %q, want Bearer manual", got)
	}
}

func TestRegisterUnaryRunsAfterBuiltins(t *testing.T) {
	fgrpc.ResetInterceptors()
	t.Cleanup(fgrpc.ResetInterceptors)

	var (
		called atomic.Bool
		seenID atomic.Value
	)
	fgrpc.RegisterUnary("test", func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		called.Store(true)
		seenID.Store(fgrpc.RequestIDFrom(ctx))
		return handler(ctx, req)
	})

	desc := echoDesc(echoMethod("Ping", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
		return wrapperspb.String("pong"), nil
	}))
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{"default": plainClient(srv.Addr(), 2*time.Second)})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-request-id", "custom-rid")
	if _, err := invoke(ctx, t, conn, "/test.Echo/Ping"); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if !called.Load() {
		t.Fatal("user interceptor was not called")
	}
	if got, _ := seenID.Load().(string); got != "custom-rid" {
		t.Fatalf("user interceptor request-id = %q, want custom-rid", got)
	}
}

func TestAuthVerifyWithAuthModule(t *testing.T) {
	// auth.Enable использует sync.Once и глобальный реестр flecta: сброс
	// реестра сделал бы повторный запуск (-count=2) нерабочим. Поэтому тест
	// оставляет auth-компоненты зарегистрированными, а приложения ниже
	// передают flecta.auth.secret, чтобы сборка была валидной.
	auth.Enable()

	desc := echoDesc(echoMethod("WhoAmI", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
		az := auth.From(ctx)
		return wrapperspb.String(fmt.Sprintf("%s|%v", az.Subject(), az.Authenticated())), nil
	}))

	app := flecta.New(
		flecta.Set("flecta.auth.secret", "flecta-grpc-test-secret-0123456789abcdef"),
		flecta.Set("flecta.grpc.addr", "127.0.0.1:0"),
		flecta.Set("flecta.grpc.insecure", true),
		flecta.Set("flecta.grpc.health", false),
		flecta.Set("flecta.grpc.reflection", false),
		flecta.WithLogger(discardLogger()),
		flecta.Config[fgrpc.Section](flecta.Path("grpc")),
		flecta.Value[descRoutable](descRoutable{desc: desc, impl: struct{}{}}),
		flecta.Of(func(c *di.Container, cfg *fgrpc.Section, l *slog.Logger) *fgrpc.Server {
			return fgrpc.NewServerWithOptions(c, cfg, l, fgrpc.WithVerifier(auth.Verify))
		}),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	srv, err := app.Container().Resolve[*fgrpc.Server]()
	if err != nil {
		t.Fatalf("resolve server: %v", err)
	}
	signer, err := app.Container().Resolve[*authjwt.Signer]()
	if err != nil {
		t.Fatalf("resolve signer: %v", err)
	}
	now := time.Now()
	token, err := signer.Sign(authjwt.Claims{
		Subject: "alice",
		Issuer:  "flecta",
		// auth.Section.Audience по умолчанию равен Issuer (fail-closed),
		// поэтому собственный access-токен обязан нести aud.
		Audience:  []string{"flecta"},
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Roles:     []string{"admin"},
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	m, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"default": plainClient(srv.Addr(), 2*time.Second),
	}})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.SetTokenSource(func(context.Context) string { return token })

	conn, err := m.Default()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	resp, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI")
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if got := resp.GetValue(); got != "alice|true" {
		t.Fatalf("handler got %q, want alice|true", got)
	}
}

// ─── manager ─────────────────────────────────────────────────────────────

func TestManagerConfigErrors(t *testing.T) {
	if _, err := fgrpc.NewManager(nil); !errors.Is(err, fgrpc.ErrNilConfig) {
		t.Fatalf("nil config err = %v", err)
	}
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"orders": {},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("empty addr err = %v", err)
	}
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		" ": {Addr: "127.0.0.1:1"},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("empty name err = %v", err)
	}
}

func TestManagerDialDefaultAndCaching(t *testing.T) {
	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient("127.0.0.1:1", time.Second),
		"orders":  plainClient("127.0.0.1:2", time.Second),
	})

	conn, err := m.Default()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	again, err := m.Dial("default")
	if err != nil {
		t.Fatalf("dial default: %v", err)
	}
	if conn != again {
		t.Fatal("Dial must cache connections")
	}

	if _, err := m.Dial("missing"); !errors.Is(err, fgrpc.ErrUnknownClient) {
		t.Fatalf("missing client err = %v", err)
	}

	// Без "default", но с единственным клиентом Default выбирает его.
	sole := newManager(t, map[string]fgrpc.ClientConfig{
		"orders": plainClient("127.0.0.1:3", time.Second),
	})
	if _, err := sole.Default(); err != nil {
		t.Fatalf("sole default: %v", err)
	}

	empty := newManager(t, nil)
	if _, err := empty.Default(); !errors.Is(err, fgrpc.ErrNoDefaultClient) {
		t.Fatalf("empty default err = %v", err)
	}
	if _, err := empty.Dial("x"); !errors.Is(err, fgrpc.ErrUnknownClient) {
		t.Fatalf("empty dial err = %v", err)
	}
}

func TestManagerCloseIdempotent(t *testing.T) {
	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient("127.0.0.1:1", time.Second),
	})
	if _, err := m.Default(); err != nil {
		t.Fatalf("default: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := m.Default(); !errors.Is(err, fgrpc.ErrManagerClosed) {
		t.Fatalf("dial after close err = %v", err)
	}
}

func TestManagerRetryAndTimeout(t *testing.T) {
	var flakyCalls atomic.Int64
	var failCalls atomic.Int64

	desc := echoDesc(
		echoMethod("Flaky", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
			if flakyCalls.Add(1) <= 2 {
				return nil, status.Error(codes.Unavailable, "try later")
			}
			return wrapperspb.String("ok"), nil
		}),
		echoMethod("Fail", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
			failCalls.Add(1)
			return nil, status.Error(codes.InvalidArgument, "bad")
		}),
		echoMethod("Slow", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
			}
			return wrapperspb.String("late"), nil
		}),
	)
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:           srv.Addr(),
			Timeout:        2 * time.Second,
			Retries:        2,
			Insecure:       true,
			AllowPlaintext: true,
		},
	})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	resp, err := invoke(context.Background(), t, conn, "/test.Echo/Flaky")
	if err != nil {
		t.Fatalf("flaky invoke: %v", err)
	}
	if resp.GetValue() != "ok" || flakyCalls.Load() != 3 {
		t.Fatalf("flaky = %q after %d calls, want ok after 3", resp.GetValue(), flakyCalls.Load())
	}

	if _, err := invoke(context.Background(), t, conn, "/test.Echo/Fail"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("fail code = %v, want InvalidArgument", status.Code(err))
	}
	if got := failCalls.Load(); got != 1 {
		t.Fatalf("non-retryable call count = %d, want 1", got)
	}

	fast := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:           srv.Addr(),
			Timeout:        50 * time.Millisecond,
			Insecure:       true,
			AllowPlaintext: true,
		},
	})
	fastConn, err := fast.Default()
	if err != nil {
		t.Fatalf("dial fast: %v", err)
	}
	if _, err := invoke(context.Background(), t, fastConn, "/test.Echo/Slow"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("slow code = %v, want DeadlineExceeded (err=%v)", status.Code(err), err)
	}
}

func TestManagerDefaultsFromConfig(t *testing.T) {
	healthSrv := fgrpc.NewServer(nil, &fgrpc.Section{
		Addr:     "127.0.0.1:0",
		Insecure: true,
		Health:   true,
	}, discardLogger())
	if err := healthSrv.Init(context.Background()); err != nil {
		t.Fatalf("init health server: %v", err)
	}
	t.Cleanup(func() { _ = healthSrv.Close() })

	path := filepath.Join(t.TempDir(), "config.json")
	body := fmt.Sprintf(`{"flecta":{"grpc":{"clients":{"default":{"addr":%q,"insecure":true,"allow_plaintext":true,"retries":0}}}}}`, healthSrv.Addr())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.WithLogger(discardLogger()),
		flecta.Set("flecta.auth.secret", "flecta-grpc-test-secret-0123456789abcdef"),
		flecta.Config[fgrpc.Section](flecta.Path("grpc")),
		flecta.Of(fgrpc.NewManager),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	mgr, err := app.Container().Resolve[*fgrpc.Manager]()
	if err != nil {
		t.Fatalf("resolve manager: %v", err)
	}
	// insecure и allow_plaintext заданы явно, timeout пропущен в JSON:
	// UnmarshalJSON обязан подставить 10s, иначе клиент попадёт в
	// мгновенный дедлайн.
	conn, err := mgr.Default()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health check through config client: %v", err)
	}
	if resp.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", resp.Status)
	}
}

// ─── Close / жизненный цикл ──────────────────────────────────────────────

func TestServerCloseIdempotent(t *testing.T) {
	srv := fgrpc.NewServer(nil, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	if err := srv.Close(); err != nil {
		t.Fatalf("close before init: %v", err)
	}
	if err := srv.Init(context.Background()); !errors.Is(err, fgrpc.ErrServerClosed) {
		t.Fatalf("init after close err = %v", err)
	}

	srv = fgrpc.NewServer(nil, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if srv.Addr() == "" || srv.GRPC() == nil {
		t.Fatal("server is not running")
	}
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("second init must be a no-op: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestServerInFlectaApp(t *testing.T) {
	app := flecta.New(
		flecta.Set("flecta.grpc.addr", "127.0.0.1:0"),
		flecta.Set("flecta.grpc.insecure", true),
		flecta.Set("flecta.grpc.health", false),
		flecta.Set("flecta.grpc.reflection", false),
		flecta.Set("flecta.auth.secret", "flecta-grpc-test-secret-0123456789abcdef"),
		flecta.WithLogger(discardLogger()),
		flecta.Config[fgrpc.Section](flecta.Path("grpc")),
		flecta.Of(fgrpc.NewServer),
		flecta.Of(fgrpc.NewManager),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	srv, err := app.Container().Resolve[*fgrpc.Server]()
	if err != nil {
		t.Fatalf("resolve server: %v", err)
	}
	if srv.Addr() == "" {
		t.Fatal("server is not listening")
	}
	if _, err := app.Container().Resolve[*fgrpc.Manager](); err != nil {
		t.Fatalf("resolve manager: %v", err)
	}

	if err := app.Close(ctx); err != nil {
		t.Fatalf("app close: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("server close after app close: %v", err)
	}
}
