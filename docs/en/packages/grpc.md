# grpc

Package `grpc` (`github.com/baibeicha/flecta/grpc`) provides gRPC server and client management for `flecta`, including DI-driven service registration (`Routable`), TLS/mTLS, built-in interceptor chains, Bearer token authentication, and observer metrics.

## Constants

- `DefaultAddr = ":9090"` — default gRPC server listen address.
- `DefaultMaxMsgSize = 4 << 20` — default max inbound/outbound message size (4 MiB).
- `DefaultClientTimeout = 10 * time.Second` — default per-RPC client timeout.
- `DefaultShutdownTimeout = 10 * time.Second` — default graceful shutdown timeout before `Stop`.
- `TLSClientAuthNone = "none"` — do not request client certificates.
- `TLSClientAuthRequest = "request"` — request client certificate without verification.
- `TLSClientAuthRequire = "require"` — require and verify client certificate against `CAFile`.
- `TLSClientAuthVerify = "verify"` — alias for `TLSClientAuthRequire`.

## Functions

- `func Enable(opts ...Option)` — registers `flecta.grpc`, `*Server`, and `*Manager` in `flecta` (idempotent).
- `func Module(opts ...Option) flecta.Component` — returns a stateless `flecta.Component` bundle for `grpc`.
- `func RegisterUnary(id string, fn UnaryInterceptor)` — registers a global unary server interceptor.
- `func RegisterStream(id string, fn StreamInterceptor)` — registers a global stream server interceptor.
- `func ResetInterceptors()` — clears registered global interceptors (for tests).
- `func RegisterObserver(o Observer)` — registers a global RPC observer.
- `func ResetObservers()` — clears registered global observers (for tests).
- `func MetricsObserver(reg *metrics.Registry) Observer` — returns an `Observer` recording `flecta_grpc_requests_total` and `flecta_grpc_request_duration_seconds`.
- `func RequestIDFrom(ctx context.Context) string` — extracts the request ID from `ctx`.
- `func WithRequestID(ctx context.Context, id string) context.Context` — stores a request ID in `ctx`.
- `func PrincipalFrom(ctx context.Context) (*auth.Principal, bool)` — extracts the authenticated `*auth.Principal` from `ctx`.
- `func Allowed(ctx context.Context, authorities ...string) bool` — checks whether the principal in `ctx` has any of `authorities`.

### Authorization Interceptors

- `func HasAuthority(authority string) UnaryInterceptor` / `func HasAuthorityStream(authority string) StreamInterceptor`
- `func HasAnyAuthority(authorities ...string) UnaryInterceptor` / `func HasAnyAuthorityStream(authorities ...string) StreamInterceptor`
- `func HasRole(role string) UnaryInterceptor` / `func HasRoleStream(role string) StreamInterceptor`
- `func HasAnyRole(roles ...string) UnaryInterceptor` / `func HasAnyRoleStream(roles ...string) StreamInterceptor`
- `func HasScope(scope string) UnaryInterceptor` / `func HasScopeStream(scope string) StreamInterceptor`
- `func HasAnyScope(scopes ...string) UnaryInterceptor` / `func HasAnyScopeStream(scopes ...string) StreamInterceptor`

## Types

### Server & Routable

- `type Routable interface` — implemented by DI components that register gRPC services on `*grpc.Server`.
- `type Server struct` — gRPC server with lifecycle hooks and built-in interceptors (`recover -> request-id -> access-log -> metrics -> auth`).
- `func NewServer(c *di.Container, cfg *Section, l *slog.Logger) *Server` — creates a `Server`.
- `func NewServerWithOptions(c *di.Container, cfg *Section, l *slog.Logger, opts ...Option) *Server` — creates a `Server` with `Option`s.
- `func (s *Server) Init(ctx context.Context) error` — binds the listener, registers `Routable` services, and starts serving.
- `func (s *Server) Shutdown(ctx context.Context) error` — gracefully stops the server within `ctx` deadline or `DefaultShutdownTimeout`.
- `func (s *Server) Close() error` — closes the server.
- `func (s *Server) Addr() string` — returns the bound listener address.
- `func (s *Server) GRPC() *grpc.Server` — returns the underlying `*grpc.Server` (`nil` before `Init`).

### Manager & ClientConfig

- `type Manager struct` — manages named gRPC client connections.
- `func NewManager(cfg *Section) (*Manager, error)` — creates a `Manager` from `cfg`.
- `func (m *Manager) Dial(name string) (*grpc.ClientConn, error)` — returns or dials a named client connection.
- `func (m *Manager) Default() (*grpc.ClientConn, error)` — returns the `"default"` client connection.
- `func (m *Manager) SetTokenSource(fn func(ctx context.Context) string)` — sets a Bearer token source for outgoing RPCs.
- `func (m *Manager) Close() error` — closes all managed client connections.
- `func (m *Manager) Shutdown(ctx context.Context) error` — DI shutdown hook (calls `Close`).
- `type ClientConfig struct` — per-client configuration with `UnmarshalJSON(data []byte) error`.

### Configuration & Options

- `type Section struct` — `flecta.grpc` configuration section.
- `type TLSSection struct` — TLS/mTLS settings (`CertFile`, `KeyFile`, `CAFile`, `ClientAuth`, `ServerName`, `Insecure`).
- `type Option func(*serverOptions)` — configures `Server`.
- `func WithVerifier(v Verifier) Option` — enables Bearer token authentication using `v`.
- `type Verifier func(ctx context.Context, token string) (*auth.Principal, error)` — token verification function.

### Interceptors & Observers

- `type UnaryInterceptor = grpc.UnaryServerInterceptor`
- `type StreamInterceptor = grpc.StreamServerInterceptor`
- `type Event struct` — RPC event (`Method`, `Code`, `Duration`, `Err`).
- `type Observer interface { Observe(ctx context.Context, ev Event) }`
- `type ObserverFunc func(ctx context.Context, ev Event)` with `Observe(ctx context.Context, ev Event)`.
