# Package `web`

Import path: `github.com/baibeicha/flecta/web`

HTTP server, radix-tree router, typed request/response binding, middleware pipeline, security gates, and multipart upload handling for `flecta`.

## Configuration

### `HTTPSection`

Configuration section bound to `flecta.http`. Includes listener address, TLS settings, timeouts, trusted proxies, body size limits, security headers, trusted hosts, upload limits, and pprof exposure.

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `HTTPSection` at `flecta.http` and `NewServer`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).

## Server

### `Server`

#### `NewServer(c *di.Container, cfg *HTTPSection, l *slog.Logger) *Server`

Creates a `*Server` with its `*Router` and registers middleware providers.

#### `(s *Server) Router() *Router`

Returns the underlying `*Router`.

#### `(s *Server) Init(ctx context.Context) error`

Freezes the router and starts the HTTP/HTTPS listener.

#### `(s *Server) Shutdown(ctx context.Context) error`

Gracefully shuts down the HTTP server.

#### `(s *Server) Addr() string`

Returns the bound listener address.

## Router & Middleware

### `Router`

Radix-tree HTTP router supporting route groups, per-route and global middleware, and static file serving.

- `NewRouter() *Router`
- `(r *Router) GET(pattern string, h any, mw ...Middleware)`
- `(r *Router) POST(pattern string, h any, mw ...Middleware)`
- `(r *Router) PUT(pattern string, h any, mw ...Middleware)`
- `(r *Router) PATCH(pattern string, h any, mw ...Middleware)`
- `(r *Router) DELETE(pattern string, h any, mw ...Middleware)`
- `(r *Router) Static(prefix, dir string)` / `(r *Router) StaticE(prefix, dir string) error`: Serves static files safely (rejects symlinks and directory traversal).
- `(r *Router) RegisterMiddleware(id string, mw Middleware)`
- `(r *Router) Use(mw ...Middleware)`
- `(r *Router) UseBefore(id string, mw ...Middleware)` / `(r *Router) UseAfter(id string, mw ...Middleware)`
- `(r *Router) RegisterMiddlewareBefore(target, id string, mw Middleware)` / `(r *Router) RegisterMiddlewareAfter(target, id string, mw Middleware)`
- `(r *Router) Replace(id string, mw Middleware)`
- `(r *Router) Middlewares() []string` / `(r *Router) HasMiddleware(id string) bool`
- `(r *Router) Routes() []*Route`
- `(r *Router) SetNotFound(h http.Handler)`
- `(r *Router) SetMethodNotAllowed(h func(w http.ResponseWriter, req *http.Request, allowed []string))`
- `(r *Router) SetUploadConfig(cfg UploadConfig)`
- `(r *Router) SetErrorMapper(m ErrorMapper)`
- `(r *Router) Freeze(dispatch func(*Route) http.Handler) error` / `(r *Router) FreezeDefault() error`
- `(r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request)`

### Built-in Middleware Constants & Interfaces

- `MWClientIP = "client-ip"`
- `MWBodyLimit = "body-limit"`
- `MWSecurityHeaders = "security-headers"`
- `MWTrustedHosts = "trusted-hosts"`
- `MiddlewareProvider`: Interface for DI components that automatically register global middleware.
- `ScopeFactory`: Interface for creating per-request DI scopes.
- `TrustedProxies(cidrs []string) (Middleware, error)`

## Request, Response, Context & Security

- Context helpers: `WithScope`, `Scope`, `WithRequest`, `Request`, `WithResponse`, `Response`, `WithRequestID`, `RequestIDFrom`, `ClientIP`, `RoutePattern`.
- `Raw(h http.Handler) any`: Wraps a standard `http.Handler` for use as a `web` route handler.
- `FieldError`: Validation/binding error for a specific input field.
- `ResponseBody`, `JSON(status int, body any) ResponseBody`, `StatusError(status int, msg string) error`, `ErrorMapper`, `WriteError(w http.ResponseWriter, req *http.Request, err error)`.
- Security gates:
  - `Principal` interface, `WithPrincipal`, `PrincipalFrom`
  - `HasAuthority(authority string) Middleware`
  - `HasAnyAuthority(authorities ...string) Middleware`
  - `HasRole(role string) Middleware`
  - `HasAnyRole(roles ...string) Middleware`
  - `HasScope(scope string) Middleware`

## Multipart Uploads

- `DefaultMaxUploadBytes int64 = 32 << 20` (32 MiB)
- `DefaultMaxUploadFiles = 10`
- `Upload`: Represents an uploaded file with `Open() (multipart.File, error)`, `ReadAll() ([]byte, error)`, `Header() *multipart.FileHeader`, `SafeName() string`.
- `UploadConfig` / `DefaultUploadConfig() UploadConfig`: Configures max file size, max file count, and allowed MIME types.
