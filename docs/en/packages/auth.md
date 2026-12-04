# Package `auth`

Import path: `github.com/baibeicha/flecta/auth`

Authentication and authorization for `flecta/web`. Supports stateless JWT mode and stateful server-side sessions, key rotation, password encoding, double-submit CSRF protection for cookies, token revocation, and Spring-style access rules.

## Constants

Built-in route names for `WithoutRoute`:
- `RouteLogin = "login"`
- `RouteLogout = "logout"`
- `RouteRefresh = "refresh"`
- `RouteMe = "me"`
- `RouteCSRF = "csrf"`

CSRF header:
- `HeaderCSRF = "X-CSRF-Token"`

## Interfaces

### `Authorization`

Scoped authorization state for the current request.

```go
type Authorization interface {
    Authenticated() bool
    Subject() string
    Principal() *Principal
    Authorities() []string
    Has(authority string) bool
    Token() string
    Expires() time.Time
}
```

### `Revoker`

Thread-safe denylist of revoked token IDs (`jti`).

```go
type Revoker interface {
    Revoke(ctx context.Context, jti string, until time.Time) error
    Revoked(ctx context.Context, jti string) (bool, error)
}
```

### `Store`

Session storage by session ID.

```go
type Store interface {
    Get(ctx context.Context, id string) (*Session, bool)
    Put(ctx context.Context, id string, s *Session) error
    Delete(ctx context.Context, id string) error
}
```

### `SubjectStore`

Extended `Store` capable of deleting all sessions for a subject (used by OIDC back-channel logout and stateful logout).

```go
type SubjectStore interface {
    Store
    DeleteBySubject(ctx context.Context, subject string) error
}
```

## Structs

### `Section`

Configuration section `flecta.auth`.

```go
type Section struct {
    Mode                   string           `json:"mode" default:"stateless" validate:"oneof=stateless stateful"`
    Algorithm              string           `json:"alg" default:"HS256" validate:"oneof=HS256 HS384 HS512 RS256 RS384 RS512 ES256 ES384"`
    Issuer                 string           `json:"issuer" default:"flecta"`
    Audience               string           `json:"audience"`
    Secret                 config.Secret    `json:"secret"`
    PrivateKey             string           `json:"private_key"`
    PublicKey              string           `json:"public_key"`
    PrivateKeyFile         string           `json:"private_key_file"`
    PublicKeyFile          string           `json:"public_key_file"`
    KeyID                  string           `json:"key_id"`
    Keys                   []KeyConfig      `json:"keys"`
    TTL                    time.Duration    `json:"ttl" default:"15m"`
    RefreshTTL             time.Duration    `json:"refresh_ttl" default:"168h"`
    AbsoluteTTL            time.Duration    `json:"absolute_ttl" default:"720h"`
    Header                 string           `json:"header" default:"Authorization"`
    CSRF                   bool             `json:"csrf" default:"false"`
    AllowCookieWithoutCSRF bool             `json:"allow_cookie_without_csrf" default:"false"`
    TrustedOrigins         []string         `json:"trusted_origins"`
    Cookie                 *CookieSection   `json:"cookie"`
    Routes                 *RoutesSection   `json:"routes"`
    Store                  *StoreSection    `json:"store"`
    Password               *PasswordSection `json:"password"`
}
```

### `KeyConfig`

Single key entry in `Section.Keys` for key rotation.

```go
type KeyConfig struct {
    KeyID          string        `json:"key_id"`
    Algorithm      string        `json:"alg"`
    Secret         config.Secret `json:"secret"`
    PrivateKey     string        `json:"private_key"`
    PublicKey      string        `json:"public_key"`
    PrivateKeyFile string        `json:"private_key_file"`
    PublicKeyFile  string        `json:"public_key_file"`
}
```

### `CookieSection`

Session and token cookie configuration.

```go
type CookieSection struct {
    Enabled     bool   `json:"enabled" default:"false"`
    Name        string `json:"name" default:"sid"`
    RefreshName string `json:"refresh_name" default:"sid_refresh"`
    CSRFName    string `json:"csrf_name" default:"csrf_token"`
    Secure      bool   `json:"secure" default:"true"`
    HTTPOnly    bool   `json:"http_only" default:"true"`
    SameSite    string `json:"same_site" default:"lax" validate:"oneof=lax strict none default"`
    Path        string `json:"path" default:"/"`
    Domain      string `json:"domain"`
}
```

### `RoutesSection`

Paths for built-in auth routes.

```go
type RoutesSection struct {
    Login   string `json:"login" default:"/auth/login"`
    Logout  string `json:"logout" default:"/auth/logout"`
    Refresh string `json:"refresh" default:"/auth/refresh"`
    Me      string `json:"me" default:"/auth/me"`
    CSRF    string `json:"csrf" default:"/auth/csrf"`
}
```

### `StoreSection`

Session store configuration.

```go
type StoreSection struct {
    Type  string        `json:"type" default:"memory"`
    Redis *RedisSection `json:"redis"`
}
```

### `RedisSection`

Redis store configuration (for `auth/storeredis`).

```go
type RedisSection struct {
    Addr     string        `json:"addr" default:"localhost:6379"`
    Username string        `json:"username"`
    Password config.Secret `json:"password"`
    DB       int           `json:"db" default:"0"`
    Prefix   string        `json:"prefix" default:"flecta:session:"`
    TTL      time.Duration `json:"ttl" default:"24h"`
    TLS      *TLSSection   `json:"tls"`
}
```

### `TLSSection`

TLS configuration for Redis (`auth.RedisSection.TLS`).

```go
type TLSSection struct {
    CAFile             string `json:"ca_file"`
    CertFile           string `json:"cert_file"`
    KeyFile            string `json:"key_file"`
    ServerName         string `json:"server_name"`
    InsecureSkipVerify bool   `json:"insecure_skip_verify"`
    AllowInsecure      bool   `json:"allow_insecure"`
}
```

### `PasswordSection`

Password encoder configuration.

```go
type PasswordSection struct {
    Encoder    string `json:"encoder" default:"bcrypt" validate:"oneof=pbkdf2 bcrypt argon2id"`
    Cost       int    `json:"cost" default:"12"`
    Iterations int    `json:"iterations" default:"600000"`
    Memory     uint32 `json:"memory" default:"65536"`
    Time       uint32 `json:"time" default:"3"`
    Threads    uint8  `json:"threads" default:"2"`
}
```

### `Credentials`

Default login/password payload.

```go
type Credentials struct {
    Username string `json:"username" validate:"required"`
    Password string `json:"password" validate:"required"`
}
```

### `Principal`

Authenticated subject.

```go
type Principal struct {
    Subject string
    Roles   []string
    Scopes  []string
    Extra   map[string]any
    Expires time.Time
}
```

#### Functions & Methods

- `NewPrincipal(subject string) *Principal`: Creates a new `Principal`.
- `Authorities() []string`: Returns roles and scopes formatted as `role:<r>` and `scope:<s>`.
- `WithRoles(roles ...string) *Principal`: Appends roles.
- `WithScopes(scopes ...string) *Principal`: Appends scopes.

### `Session`

Server-side stateful session.

```go
type Session struct {
    Subject string
    Roles   []string
    Scopes  []string
    Created time.Time
    Expires time.Time
    Refresh bool
}
```

### `Controller`

Built-in auth routes controller.

- `Encoder() password.Encoder`: Returns the configured password encoder.
- `Routes(r *web.Router)`: Registers built-in auth routes.

### `MemoryRevoker`

In-memory `Revoker` implementation for a single instance.

- `NewMemoryRevoker() Revoker`: Creates an in-memory denylist.
- `Revoke(_ context.Context, jti string, until time.Time) error`: Records `jti` until `until`.
- `Revoked(_ context.Context, jti string) (bool, error)`: Checks whether `jti` is currently revoked.

### `MemoryStore`

In-memory `Store` with lazy expiration cleanup.

- `NewMemoryStore() *MemoryStore`: Creates an in-memory store.
- `Get(_ context.Context, id string) (*Session, bool)`
- `Put(_ context.Context, id string, sess *Session) error`
- `Delete(_ context.Context, id string) error`
- `DeleteBySubject(_ context.Context, subject string) error`

### `Rule` & `RuleBuilder`

Spring-style access control rules.

- `AnyRequest() RuleBuilder`: Matches any request path.
- `Match(pattern string) RuleBuilder`: Matches a path pattern (`*` for segment, `**` for tail; patterns without wildcards match subpaths).
- `(b RuleBuilder) Authenticated() Rule`: Requires any authenticated principal.
- `(b RuleBuilder) HasAnyAuthority(authorities ...string) Rule`: Requires at least one authority.
- `(b RuleBuilder) HasAnyRole(roles ...string) Rule`: Requires at least one role.
- `(b RuleBuilder) HasAuthority(authority string) Rule`: Requires a specific authority.
- `(b RuleBuilder) HasRole(role string) Rule`: Requires a specific role.
- `(b RuleBuilder) PermitAll() Rule`: Allows all requests.

## Types

### `Option`

```go
type Option func(*options)
```

- `WithAuthenticator(fn func(ctx context.Context, c Credentials) (*Principal, error)) Option`
- `WithEncoder(e password.Encoder) Option`
- `WithLogin(h any) Option`
- `WithLogout(h any) Option`
- `WithMe(h any) Option`
- `WithRefresh(h any) Option`
- `WithRevoker(r Revoker) Option`
- `WithRules(r ...Rule) Option`
- `WithStore(s Store) Option`
- `WithoutRoute(name string) Option`

### `StoreFactory`

```go
type StoreFactory func(cfg *Section) (Store, error)
```

## Functions

- `Enable(opts ...Option)`: Registers the auth module once via `flecta.UseOnce`.
- `Module(opts ...Option) flecta.Component`: Returns the stateless auth `flecta.Component`.
- `Middleware() web.Middleware`: Validates tokens, populates scoped `Authorization`, and enforces `Rule`s.
- `From(ctx context.Context) Authorization`: Returns the request's `Authorization` (anonymous if auth is not enabled).
- `Set(ctx context.Context, p *Principal, token string, exp time.Time) error`: Populates scoped authorization for external authenticators (e.g., OIDC, API keys).
- `Verify(ctx context.Context, token string) (*Principal, error)`: Verifies a Bearer token outside HTTP handlers within the current request scope.
- `NewEncoder(cfg *Section) (password.Encoder, error)`: Creates a `password.Encoder` from config.
- `NewSigner(cfg *Section) (*jwt.Signer, error)`: Creates a `*jwt.Signer` from config (supports `Section.Keys` for rotation).
- `NewStore(cfg *Section) (Store, error)`: Creates a `Store` from config.
- `RegisterStore(name string, f StoreFactory)`: Registers a named store driver (e.g., `"redis"`).
- `NewSessionID() (string, error)`: Generates a random server session ID.
- `CookieName(cfg *Section) string`: Returns the session cookie name.
- `RefreshCookieName(cfg *Section) string`: Returns the refresh cookie name.
- `CSRFCookieName(cfg *Section) string`: Returns the CSRF cookie name.
- `SessionCookie(cfg *Section, value string, maxAge int) string`: Formats a `Set-Cookie` header value for the session cookie.
- `AddPublicPath(paths ...string)`: Marks exact paths as public for the auth middleware.
- `IsPublicPath(path string) bool`: Reports whether `path` is registered as public.
