package grpc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/di"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

// Routable — сервис, который регистрирует себя на gRPC-сервере (аналог
// web.Routable). Обнаруживается в DI-контейнере автоматически в Init.
type Routable interface {
	Register(*grpc.Server)
}

// Verifier проверяет Bearer-токен. Сигнатура совпадает с auth.Verify.
type Verifier func(ctx context.Context, token string) (*auth.Principal, error)

type serverOptions struct {
	verifier Verifier
}

// Option настраивает сервер, создаваемый Enable/NewServerWithOptions.
type Option func(*serverOptions)

// WithVerifier включает auth-интерсептор с указанной проверкой токена.
// nil отключает проверку (значение по умолчанию).
func WithVerifier(v Verifier) Option {
	return func(o *serverOptions) { o.verifier = v }
}

// Server — gRPC-сервер: listener, регистрация сервисов, graceful stop.
type Server struct {
	container *di.Container
	cfg       Section
	log       *slog.Logger
	verifier  Verifier

	// cfgErr — ошибка TLS-секции, которую некуда вернуть из NewServer;
	// отдаётся из Init вместе с остальными ошибками конфигурации.
	cfgErr error

	mu        sync.Mutex
	initMu    sync.Mutex
	grpc      *grpc.Server
	ln        net.Listener
	addr      string
	health    *health.Server
	closed    bool
	closeErr  error
	closeDone chan struct{}
}

// NewServer создаёт сервер с настройками по умолчанию (без auth). Конструктор
// совместим с flecta.Of и DI: контейнер, секция и slog.Logger внедряются.
//
// TLS-секция проверяется здесь же (cert_file без key_file, неизвестный
// client_auth, client_auth без ca_file), но ошибка возвращается из Init:
// сигнатура конструктора фиксирована для DI, как у web.NewServer.
func NewServer(c *di.Container, cfg *Section, l *slog.Logger) *Server {
	return NewServerWithOptions(c, cfg, l)
}

// NewServerWithOptions создаёт сервер с явными опциями (например,
// WithVerifier). В отличие от NewServer, не используется напрямую в
// flecta.Of из-за вариативного аргумента; Enable инкапсулирует это.
func NewServerWithOptions(c *di.Container, cfg *Section, l *slog.Logger, opts ...Option) *Server {
	if l == nil {
		l = slog.Default()
	}
	o := &serverOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	section := normalizeSection(cfg)
	var cfgErr error
	if err := validateServerConfig(&section); err != nil {
		cfgErr = fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	return &Server{
		container: c,
		cfg:       section,
		log:       l,
		verifier:  o.verifier,
		cfgErr:    cfgErr,
		closeDone: make(chan struct{}),
	}
}

type moduleKey struct{}

// Module возвращает stateless-бандл grpc (секция flecta.grpc, *Server и *Manager).
func Module(opts ...Option) flecta.Component {
	constructor := any(NewServer)
	if len(opts) > 0 {
		constructor = func(c *di.Container, cfg *Section, l *slog.Logger) *Server {
			return NewServerWithOptions(c, cfg, l, opts...)
		}
	}
	return flecta.Module(
		flecta.Config[Section](flecta.Path("grpc")),
		flecta.Of(constructor),
		flecta.Of(NewManager),
	)
}

// Enable регистрирует модуль в flecta: секцию flecta.grpc, *Server и
// *Manager. Идемпотентен до вызова flecta.ResetRegistry; opts (например,
// WithVerifier) применяются при первом вызове.
func Enable(opts ...Option) {
	flecta.UseOnce(moduleKey{}, Module(opts...))
}

// Init поднимает listener и запускает Serve в фоне. Сервисы (Routable,
// встроенные health/reflection) регистрируются до Serve. Повторный Init
// идемпотентен; после Close возвращает ErrServerClosed.
func (s *Server) Init(ctx context.Context) error {
	_ = ctx

	s.initMu.Lock()
	defer s.initMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrServerClosed
	}
	if s.grpc != nil {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	if s.cfgErr != nil {
		return s.cfgErr
	}
	tlsConf, err := serverTLSConfig(s.cfg.TLS)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("grpc: listen %s: %w", s.cfg.Addr, err)
	}

	gs, hs, err := s.newGRPCServer(tlsConf)
	if err != nil {
		_ = ln.Close()
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		gs.Stop()
		_ = ln.Close()
		return ErrServerClosed
	}
	s.grpc = gs
	s.ln = ln
	s.addr = ln.Addr().String()
	s.health = hs
	addr := s.addr
	s.mu.Unlock()

	go func() {
		if err := gs.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			s.log.Error("grpc: serve failed", "addr", addr, "err", err)
		}
	}()
	s.log.Info("grpc: listening",
		"addr", addr,
		"services", len(gs.GetServiceInfo()),
		"health", s.cfg.Health,
		"reflection", s.cfg.Reflection || s.cfg.Debug,
		"tls", tlsConf != nil,
	)
	return nil
}

// newGRPCServer создаёт *grpc.Server, регистрирует Routable-компоненты и
// встроенные health/reflection. tlsConf (nil — plaintext) включает
// транспортные credentials. Не удерживает s.mu: Register пользовательского
// Routable может обращаться к серверу (например, к Addr).
func (s *Server) newGRPCServer(tlsConf *tls.Config) (*grpc.Server, *health.Server, error) {
	opts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(s.unaryServerInterceptors()...),
		grpc.ChainStreamInterceptor(s.streamServerInterceptors()...),
	}
	if tlsConf != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsConf)))
	}
	if s.cfg.MaxRecvMsgSize > 0 {
		opts = append(opts, grpc.MaxRecvMsgSize(s.cfg.MaxRecvMsgSize))
	}
	if s.cfg.MaxSendMsgSize > 0 {
		opts = append(opts, grpc.MaxSendMsgSize(s.cfg.MaxSendMsgSize))
	}
	gs := grpc.NewServer(opts...)

	if err := registerRoutables(gs, s.container); err != nil {
		return nil, nil, err
	}

	var hs *health.Server
	if s.cfg.Health {
		// Health и Reflection регистрируются после пользовательских сервисов.
		// Не регистрируйте grpc_health_v1 в Routable при Health=true: gRPC
		// обнаружит дубль и завершит процесс.
		hs = health.NewServer()
		healthpb.RegisterHealthServer(gs, hs)
	}
	if s.cfg.Reflection || s.cfg.Debug {
		reflection.Register(gs)
	}
	return gs, hs, nil
}

// registerRoutables обходит DI-контейнер и регистрирует все Routable.
// Паника пользовательского Register превращается в ошибку Init.
func registerRoutables(gs *grpc.Server, c *di.Container) error {
	if c == nil {
		return nil
	}
	for _, inst := range c.All() {
		r, ok := inst.(Routable)
		if !ok {
			continue
		}
		if err := registerOne(gs, r); err != nil {
			return fmt.Errorf("grpc: register %T: %w", inst, err)
		}
	}
	return nil
}

func registerOne(gs *grpc.Server, r Routable) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	r.Register(gs)
	return nil
}

// Addr возвращает фактический адрес listener (после Init) или пустую строку.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// GRPC возвращает нижележащий *grpc.Server (nil до Init).
func (s *Server) GRPC() *grpc.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grpc
}

// Close мягко останавливает сервер с таймаутом DefaultShutdownTimeout.
// Идемпотентен; повторный вызов возвращает результат первого.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultShutdownTimeout)
	defer cancel()
	return s.Shutdown(ctx)
}

// Shutdown останавливает сервер по контексту (используется DI как
// lifecycle-хук). Если у контекста нет дедлайна, применяется
// DefaultShutdownTimeout; по истечении активные RPC прерываются Stop.
func (s *Server) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// Отмена родительского контекста не должна мешать graceful stop, но
	// существующий дедлайн (например, таймаут lifecycle) уважаем.
	if _, ok := ctx.Deadline(); !ok {
		base := context.WithoutCancel(ctx)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(base, DefaultShutdownTimeout)
		defer cancel()
	}

	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		s.mu.Lock()
		err := s.closeErr
		s.mu.Unlock()
		return err
	}
	s.closed = true
	gs, ln, hs := s.grpc, s.ln, s.health
	s.mu.Unlock()

	var err error
	if gs != nil {
		if hs != nil {
			hs.Shutdown()
		}
		err = gracefulStop(ctx, gs, ln)
	} else if ln != nil {
		_ = ln.Close()
	}

	s.mu.Lock()
	s.closeErr = err
	close(s.closeDone)
	s.mu.Unlock()
	return err
}

// gracefulStop ждёт GracefulStop, а по таймауту принудительно останавливает
// сервер. listener закрывается в любом случае.
func gracefulStop(ctx context.Context, gs *grpc.Server, ln net.Listener) error {
	done := make(chan struct{})
	go func() {
		gs.GracefulStop()
		close(done)
	}()

	var err error
	select {
	case <-done:
	case <-ctx.Done():
		// Stop прерывает активные RPC; GracefulStop после этого обычно
		// возвращается сам, но обработчик может игнорировать отмену —
		// поэтому не ждём его вечно и соблюдаем таймаут Close.
		gs.Stop()
		err = ctx.Err()
	}
	if ln != nil {
		_ = ln.Close()
	}
	return err
}
