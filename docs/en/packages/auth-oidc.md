# Package `oidc`

Import path: `github.com/baibeicha/flecta/auth/oidc`

OAuth2/OIDC integration for `flecta`: resource server (JWT/introspection + DPoP), Authorization Code flow with PKCE, and front-channel/back-channel logout.

## Constants

- `StateTTL = 10 * time.Minute`: Lifetime of a server-side pending login state record.

## Variables

- `ErrAudienceRequired`: Returned when `ResourceServer` is true and `Audience` is empty.
- `ErrPublicURLRequired`: Returned when `DPoP` is true and `PublicURL` is empty.
- `ErrReplayStoreRequired`: Returned when `DPoP` is true with a Redis store, `dpop.UseReplayStore` is not configured, and `AllowInMemoryReplay` is false.
- `ErrStateNotFound`: Returned when a login state record is missing, expired, or already consumed.

## Interfaces

### `StateStore`

Thread-safe, one-time storage for OIDC login attempt state.

```go
type StateStore interface {
    Put(ctx context.Context, id string, st State, ttl time.Duration) error
    Take(ctx context.Context, id string) (State, error)
}
```

- `Put(ctx context.Context, id string, st State, ttl time.Duration) error`: Stores `st` for `ttl`.
- `Take(ctx context.Context, id string) (State, error)`: Atomically retrieves and deletes `st`, returning `ErrStateNotFound` if missing or expired.

## Structs

### `Section`

Configuration section `flecta.oidc`.

```go
type Section struct {
    Issuer              string         `json:"issuer" validate:"required"`
    Audience            string         `json:"audience"`
    ClientID            string         `json:"client_id"`
    ClientSecret        config.Secret  `json:"client_secret"`
    RedirectURL         string         `json:"redirect_url" default:"/auth/oidc/callback"`
    AfterLogin          string         `json:"after_login" default:"/"`
    Scopes              []string       `json:"scopes" default:"openid"`
    PublicURL           string         `json:"public_url"`
    ResourceServer      bool           `json:"resource_server" default:"true"`
    Login               bool           `json:"login" default:"false"`
    Introspection       bool           `json:"introspection" default:"false"`
    DPoP                bool           `json:"dpop" default:"false"`
    AllowInMemoryReplay bool           `json:"allow_in_memory_replay" default:"false"`
    FrontChannelLogout  bool           `json:"frontchannel_logout" default:"true"`
    BackChannelLogout   bool           `json:"backchannel_logout" default:"true"`
    RolesClaim          string         `json:"roles_claim" default:"roles"`
    ScopesClaim         string         `json:"scopes_claim" default:"scope"`
    AccessTokenTypes    []string       `json:"access_token_types"`
    HTTPTimeout         time.Duration  `json:"http_timeout" default:"10s"`
    StateCookie         string         `json:"state_cookie" default:"flecta_oidc_state"`
    CookieSecure        bool           `json:"cookie_secure" default:"true"`
    SessionTTL          time.Duration  `json:"session_ttl" default:"24h"`
    Routes              *RoutesSection `json:"routes"`
}
```

### `RoutesSection`

Paths for built-in OIDC routes.

```go
type RoutesSection struct {
    Login        string `json:"login" default:"/auth/oidc/login"`
    Callback     string `json:"callback" default:"/auth/oidc/callback"`
    Logout       string `json:"logout" default:"/auth/oidc/logout"`
    FrontChannel string `json:"front_channel" default:"/auth/oidc/frontchannel-logout"`
    BackChannel  string `json:"back_channel" default:"/auth/oidc/backchannel-logout"`
}
```

### `State`

Server-side login attempt state.

```go
type State struct {
    Nonce     string
    Verifier  string
    CreatedAt time.Time
}
```

- `Nonce`: Authorization request nonce (verified against the ID token).
- `Verifier`: PKCE `code_verifier` (S256).
- `CreatedAt`: Creation timestamp.

### `MemoryStateStore`

In-memory `StateStore` for a single instance.

#### Functions

- `NewMemoryStateStore() *MemoryStateStore`: Creates an in-memory `StateStore`.

#### Methods on `MemoryStateStore`

- `Put(_ context.Context, id string, st State, ttl time.Duration) error`: Stores `st` for `ttl` (defaults to `StateTTL` if `ttl <= 0`).
- `Take(_ context.Context, id string) (State, error)`: Atomically deletes and returns `st` (returns `ErrStateNotFound` if missing or expired).

### `Provider`

Handles OIDC discovery, JWKS, OAuth2 configuration, and ID token verification.

#### Functions

- `NewProvider(ctx context.Context, cfg *Section) (*Provider, error)`: Performs OIDC discovery and prepares keys and endpoints.

### `Service`

Resource server that validates provider access tokens and populates `flecta/auth` scoped authorization. Implements `web.MiddlewareProvider`.

#### Functions

- `NewService(p *Provider, cfg *Section, authCfg *auth.Section, store auth.Store) (*Service, error)`: Creates a `Service`. Requires stateful `auth` when `cfg.Login` is true.

#### Methods on `Service`

- `Middleware() web.Middleware`: Validates the provider Bearer/DPoP token.
- `MiddlewarePriority() int`: Returns middleware priority placing OIDC before CORS, rate limiting, and `auth`.

### `Controller`

Built-in OIDC routes (`login`, `callback`, `logout`, `frontchannel-logout`, `backchannel-logout`). Implements `web.Routable`.

#### Functions

- `NewController(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store) *Controller`: Creates a `Controller` with `MemoryStateStore`.
- `NewControllerWithStateStore(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store, states StateStore) *Controller`: Creates a `Controller` with an explicit `StateStore` (or `MemoryStateStore` if `states == nil`).

#### Methods on `Controller`

- `Routes(r *web.Router)`: Registers OIDC routes when `cfg.Login` is enabled.

## Functions

- `Module() flecta.Component`: Returns a stateless `flecta.Component` bundling `Section` (`flecta.Path("oidc")`), `Provider`, `StateStore`, `Service`, and `Controller`.
- `Enable()`: Registers `Module()` once via `flecta.UseOnce`.
