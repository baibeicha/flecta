# grpc

Пакет `grpc` (`github.com/baibeicha/flecta/grpc`) предоставляет gRPC-сервер и клиентский менеджер для `flecta`, включая регистрацию сервисов через DI (`Routable`), TLS/mTLS, встроенную цепочку интерсепторов, аутентификацию по Bearer-токену и метрики наблюдателей.

## Константы

- `DefaultAddr = ":9090"` — адрес gRPC-сервера по умолчанию.
- `DefaultMaxMsgSize = 4 << 20` — лимит размера входящего/исходящего сообщения по умолчанию (4 МиБ).
- `DefaultClientTimeout = 10 * time.Second` — таймаут одного клиентского вызова по умолчанию.
- `DefaultShutdownTimeout = 10 * time.Second` — таймаут graceful shutdown до принудительного `Stop`.
- `TLSClientAuthNone = "none"` — не запрашивать клиентский сертификат.
- `TLSClientAuthRequest = "request"` — запрашивать клиентский сертификат без проверки.
- `TLSClientAuthRequire = "require"` — требовать и проверять клиентский сертификат по `CAFile`.
- `TLSClientAuthVerify = "verify"` — синоним `TLSClientAuthRequire`.

## Функции

- `func Enable(opts ...Option)` — регистрирует `flecta.grpc`, `*Server` и `*Manager` в `flecta` (идемпотентно).
- `func Module(opts ...Option) flecta.Component` — возвращает stateless-бандл `flecta.Component` для `grpc`.
- `func RegisterUnary(id string, fn UnaryInterceptor)` — регистрирует глобальный unary-интерсептор сервера.
- `func RegisterStream(id string, fn StreamInterceptor)` — регистрирует глобальный stream-интерсептор сервера.
- `func ResetInterceptors()` — очищает глобальный реестр интерсепторов (для тестов).
- `func RegisterObserver(o Observer)` — регистрирует глобального наблюдателя RPC.
- `func ResetObservers()` — очищает глобальный реестр наблюдателей (для тестов).
- `func MetricsObserver(reg *metrics.Registry) Observer` — возвращает `Observer`, записывающий `flecta_grpc_requests_total` и `flecta_grpc_request_duration_seconds`.
- `func RequestIDFrom(ctx context.Context) string` — извлекает идентификатор запроса из `ctx`.
- `func WithRequestID(ctx context.Context, id string) context.Context` — сохраняет идентификатор запроса в `ctx`.
- `func PrincipalFrom(ctx context.Context) (*auth.Principal, bool)` — извлекает аутентифицированного `*auth.Principal` из `ctx`.
- `func Allowed(ctx context.Context, authorities ...string) bool` — проверяет наличие любого из прав `authorities` у принципала в `ctx`.

### Интерсепторы авторизации

- `func HasAuthority(authority string) UnaryInterceptor` / `func HasAuthorityStream(authority string) StreamInterceptor`
- `func HasAnyAuthority(authorities ...string) UnaryInterceptor` / `func HasAnyAuthorityStream(authorities ...string) StreamInterceptor`
- `func HasRole(role string) UnaryInterceptor` / `func HasRoleStream(role string) StreamInterceptor`
- `func HasAnyRole(roles ...string) UnaryInterceptor` / `func HasAnyRoleStream(roles ...string) StreamInterceptor`
- `func HasScope(scope string) UnaryInterceptor` / `func HasScopeStream(scope string) StreamInterceptor`
- `func HasAnyScope(scopes ...string) UnaryInterceptor` / `func HasAnyScopeStream(scopes ...string) StreamInterceptor`

## Типы

### Server и Routable

- `type Routable interface` — реализуется DI-компонентами для регистрации gRPC-сервисов на `*grpc.Server`.
- `type Server struct` — gRPC-сервер с хуками жизненного цикла и встроенными интерсепторами (`recover -> request-id -> access-log -> metrics -> auth`).
- `func NewServer(c *di.Container, cfg *Section, l *slog.Logger) *Server` — создаёт `Server`.
- `func NewServerWithOptions(c *di.Container, cfg *Section, l *slog.Logger, opts ...Option) *Server` — создаёт `Server` с опциями `Option`.
- `func (s *Server) Init(ctx context.Context) error` — открывает listener, регистрирует `Routable`-сервисы и запускает обработку.
- `func (s *Server) Shutdown(ctx context.Context) error` — останавливает сервер в пределах дедлайна `ctx` или `DefaultShutdownTimeout`.
- `func (s *Server) Close() error` — закрывает сервер.
- `func (s *Server) Addr() string` — возвращает адрес активного listener'а.
- `func (s *Server) GRPC() *grpc.Server` — возвращает нижележащий `*grpc.Server` (`nil` до `Init`).

### Manager и ClientConfig

- `type Manager struct` — управляет именованными клиентскими gRPC-подключениями.
- `func NewManager(cfg *Section) (*Manager, error)` — создаёт `Manager` по `cfg`.
- `func (m *Manager) Dial(name string) (*grpc.ClientConn, error)` — возвращает или устанавливает именованное клиентское подключение.
- `func (m *Manager) Default() (*grpc.ClientConn, error)` — возвращает клиентское подключение `"default"`.
- `func (m *Manager) SetTokenSource(fn func(ctx context.Context) string)` — задаёт источник Bearer-токена для исходящих RPC.
- `func (m *Manager) Close() error` — закрывает все клиентские подключения.
- `func (m *Manager) Shutdown(ctx context.Context) error` — хук остановки DI (вызывает `Close`).
- `type ClientConfig struct` — конфигурация отдельного клиента с методом `UnmarshalJSON(data []byte) error`.

### Конфигурация и опции

- `type Section struct` — секция конфигурации `flecta.grpc`.
- `type TLSSection struct` — параметры TLS/mTLS (`CertFile`, `KeyFile`, `CAFile`, `ClientAuth`, `ServerName`, `Insecure`).
- `type Option func(*serverOptions)` — настраивает `Server`.
- `func WithVerifier(v Verifier) Option` — включает аутентификацию по Bearer-токену через `v`.
- `type Verifier func(ctx context.Context, token string) (*auth.Principal, error)` — функция проверки токена.

### Интерсепторы и наблюдатели

- `type UnaryInterceptor = grpc.UnaryServerInterceptor`
- `type StreamInterceptor = grpc.StreamServerInterceptor`
- `type Event struct` — событие RPC (`Method`, `Code`, `Duration`, `Err`).
- `type Observer interface { Observe(ctx context.Context, ev Event) }`
- `type ObserverFunc func(ctx context.Context, ev Event)` с методом `Observe(ctx context.Context, ev Event)`.
