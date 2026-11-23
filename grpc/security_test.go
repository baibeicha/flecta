package grpc_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth"
	fgrpc "github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/web"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// ─── H-04: plaintext только по явному insecure ─────────────────────────────

func TestServerRequiresExplicitInsecure(t *testing.T) {
	// TLS нет и insecure не задан — ошибка Init, listener не поднимается.
	srv := fgrpc.NewServer(nil, &fgrpc.Section{Addr: "127.0.0.1:0"}, discardLogger())
	err := srv.Init(context.Background())
	if err == nil {
		t.Fatal("Init() without TLS and insecure must fail")
	}
	if !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("error = %v, want wrap of ErrInvalidConfig", err)
	}
	if srv.Addr() != "" {
		t.Fatalf("server must not listen, addr = %q", srv.Addr())
	}
	if closeErr := srv.Close(); closeErr != nil {
		t.Fatalf("close: %v", closeErr)
	}

	// Явный insecure разрешает plaintext.
	plain := startServer(t, newContainer(t), &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	if plain.Addr() == "" {
		t.Fatal("insecure server must listen")
	}
}

func TestServerReflectionOptIn(t *testing.T) {
	// Ручная секция без флагов: reflection выключен по умолчанию.
	srv := startServer(t, newContainer(t), &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	if hasService(srv.GRPC().GetServiceInfo(), "reflection") {
		t.Fatal("reflection must be off by default")
	}

	// Debug включает reflection — этого достаточно для отладки.
	debug := startServer(t, newContainer(t), &fgrpc.Section{
		Addr:     "127.0.0.1:0",
		Insecure: true,
		Debug:    true,
	}, discardLogger())
	if !hasService(debug.GRPC().GetServiceInfo(), "reflection") {
		t.Fatal("debug must enable reflection")
	}
}

// ─── H-05: клиентский TLS по умолчанию ────────────────────────────────────

func TestManagerPlaintextNeedsAllowPlaintext(t *testing.T) {
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"default": {Addr: "127.0.0.1:1", Insecure: true},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("insecure client err = %v, want ErrInvalidConfig", err)
	}
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"default": {Addr: "127.0.0.1:1", TLS: &fgrpc.TLSSection{Insecure: true}},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("tls.insecure client err = %v, want ErrInvalidConfig", err)
	}

	// Без insecure клиент идёт по TLS: Dial к plaintext-серверу не проходит
	// health-check.
	plainSrv := startServer(t, newContainer(t), &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	tlsClient := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {Addr: plainSrv.Addr(), Timeout: 300 * time.Millisecond},
	})
	conn, err := tlsClient.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := checkHealth(context.Background(), conn); err == nil {
		t.Fatal("TLS client must not talk to a plaintext server")
	}

	// С allow_plaintext тот же клиент работает.
	optIn := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient(plainSrv.Addr(), time.Second),
	})
	conn, err = optIn.Default()
	if err != nil {
		t.Fatalf("dial opt-in: %v", err)
	}
}

// ─── H-08: Bearer-only и валидация x-request-id ───────────────────────────

func TestAuthorizationRequiresBearerPrefix(t *testing.T) {
	verify := func(_ context.Context, token string) (*auth.Principal, error) {
		if token != "good" {
			return nil, errors.New("bad token")
		}
		return &auth.Principal{Subject: "alice"}, nil
	}
	desc := echoDesc(principalMethod())
	srv := startServer(t, newContainer(t, descRoutable{desc: desc, impl: struct{}{}}),
		&fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger(), fgrpc.WithVerifier(verify))

	conn, err := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient(srv.Addr(), time.Second),
	}).Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// Голый токен без схемы Bearer не принимается, даже если он валиден.
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "good")
	if _, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("raw token code = %v, want Unauthenticated", status.Code(err))
	}
	// Basic-схема тоже не принимается.
	ctx = metadata.AppendToOutgoingContext(context.Background(), "authorization", "Basic good")
	if _, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("basic scheme code = %v, want Unauthenticated", status.Code(err))
	}
	// Bearer в нижнем регистре — допустимая схема.
	ctx = metadata.AppendToOutgoingContext(context.Background(), "authorization", "bearer good")
	if _, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI"); err != nil {
		t.Fatalf("bearer invoke: %v", err)
	}
}

func TestIncomingRequestIDValidated(t *testing.T) {
	desc := echoDesc(echoMethod("WhoAmI", func(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
		return wrapperspb.String(fgrpc.RequestIDFrom(ctx)), nil
	}))
	srv := startServer(t, newContainer(t, descRoutable{desc: desc, impl: struct{}{}}),
		&fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true}, discardLogger())
	conn, err := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient(srv.Addr(), time.Second),
	}).Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	invalid := []string{
		"bad id!",
		"bad;id",
		strings.Repeat("a", 65),
	}
	for _, id := range invalid {
		var header metadata.MD
		ctx := metadata.AppendToOutgoingContext(context.Background(), "x-request-id", id)
		resp, err := invoke(ctx, t, conn, "/test.Echo/WhoAmI", grpc.Header(&header))
		if err != nil {
			t.Fatalf("invoke with %q: %v", id, err)
		}
		got := resp.GetValue()
		if got == "" || got == id {
			t.Fatalf("invalid request-id %q was accepted (handler saw %q)", id, got)
		}
		if len(got) > 64 {
			t.Fatalf("generated request-id too long: %q", got)
		}
		if h := header.Get("x-request-id"); len(h) == 0 || h[0] != got {
			t.Fatalf("response header = %v, want %q", h, got)
		}
	}
}

// ─── H-08: authorization-гейты ────────────────────────────────────────────

func principalContext(p *auth.Principal) context.Context {
	return web.WithPrincipal(context.Background(), p)
}

func TestGatesUnary(t *testing.T) {
	alice := &auth.Principal{Subject: "alice", Roles: []string{"admin", "viewer"}, Scopes: []string{"billing:read"}}
	ctx := principalContext(alice)

	info := &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Ping"}
	handler := func(context.Context, any) (any, error) { return "ok", nil }

	if _, err := fgrpc.HasRole("admin")(ctx, nil, info, handler); err != nil {
		t.Fatalf("HasRole(admin): %v", err)
	}
	if _, err := fgrpc.HasRole("root")(ctx, nil, info, handler); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("HasRole(root) code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := fgrpc.HasAnyRole("root", "viewer")(ctx, nil, info, handler); err != nil {
		t.Fatalf("HasAnyRole: %v", err)
	}
	if _, err := fgrpc.HasScope("billing:read")(ctx, nil, info, handler); err != nil {
		t.Fatalf("HasScope: %v", err)
	}
	if _, err := fgrpc.HasAuthority("billing:read")(ctx, nil, info, handler); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("HasAuthority(scope) code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := fgrpc.HasAnyAuthority("nope", "scope:billing:read")(ctx, nil, info, handler); err != nil {
		t.Fatalf("HasAnyAuthority: %v", err)
	}

	// Без principal — Unauthenticated, а не PermissionDenied.
	if _, err := fgrpc.HasRole("admin")(context.Background(), nil, info, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("anonymous code = %v, want Unauthenticated", status.Code(err))
	}

	if !fgrpc.Allowed(ctx, "role:admin", "scope:billing:read") {
		t.Fatal("Allowed must accept granted authorities")
	}
	if fgrpc.Allowed(ctx, "role:root") {
		t.Fatal("Allowed must reject missing authority")
	}
}

func TestGatesStream(t *testing.T) {
	alice := &auth.Principal{Subject: "alice", Roles: []string{"admin"}}
	ss := &fakeServerStream{ctx: principalContext(alice)}
	info := &grpc.StreamServerInfo{FullMethod: "/test.Echo/Watch"}
	handler := func(any, grpc.ServerStream) error { return nil }

	if err := fgrpc.HasRoleStream("admin")(nil, ss, info, handler); err != nil {
		t.Fatalf("HasRoleStream(admin): %v", err)
	}
	if err := fgrpc.HasRoleStream("root")(nil, ss, info, handler); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("HasRoleStream(root) code = %v, want PermissionDenied", status.Code(err))
	}

	anonymous := &fakeServerStream{ctx: context.Background()}
	if err := fgrpc.HasScopeStream("x")(nil, anonymous, info, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("anonymous stream code = %v, want Unauthenticated", status.Code(err))
	}
}

// fakeServerStream — минимальная реализация grpc.ServerStream для гейтов.
type fakeServerStream struct{ ctx context.Context }

func (s *fakeServerStream) SetHeader(metadata.MD) error  { return nil }
func (s *fakeServerStream) SendHeader(metadata.MD) error { return nil }
func (s *fakeServerStream) SetTrailer(metadata.MD)       {}
func (s *fakeServerStream) Context() context.Context     { return s.ctx }
func (s *fakeServerStream) SendMsg(any) error            { return nil }
func (s *fakeServerStream) RecvMsg(any) error            { return nil }
