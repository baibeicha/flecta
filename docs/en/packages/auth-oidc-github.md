# Package `github`

Import path: `github.com/baibeicha/flecta/auth/oidc/github`

GitHub OAuth2 (Authorization Code + PKCE S256) login integration for `flecta/auth`. Registers the `flecta.github` config section and built-in `login`, `callback`, and `logout` routes. Because GitHub does not support OIDC, user profile and primary verified email are fetched from the GitHub REST API (`/user`, `/user/emails`), and authentication is stored in a stateful `flecta/auth` session (`auth.Store`).

## Interfaces

### `StateStore`

One-time server-side storage for OAuth2 state and PKCE verifier.

```go
type StateStore interface {
    Put(ctx context.Context, id string, st State) error
    Take(ctx context.Context, id string) (State, bool, error)
}
```

- `Put(ctx context.Context, id string, st State) error`: Stores `st` under `id`.
- `Take(ctx context.Context, id string) (State, bool, error)`: Atomically retrieves and deletes `st`.

## Structs

### `Section`

Configuration section `flecta.github`.

```go
type Section struct {
    ClientID     string         `json:"client_id" validate:"required"`
    ClientSecret config.Secret  `json:"client_secret"`
    RedirectURL  string         `json:"redirect_url" default:"/auth/github/callback"`
    AfterLogin   string         `json:"after_login" default:"/"`
    Scopes       []string       `json:"scopes" default:"read:user,user:email"`
    AuthURL      string         `json:"auth_url" default:"https://github.com/login/oauth/authorize"`
    TokenURL     string         `json:"token_url" default:"https://github.com/login/oauth/access_token"`
    APIBase      string         `json:"api_base" default:"https://api.github.com"`
    SessionTTL   time.Duration  `json:"session_ttl" default:"24h"`
    CookieSecure bool           `json:"cookie_secure" default:"true"`
    StateCookie  string         `json:"state_cookie" default:"flecta_github_state"`
    Routes       *RoutesSection `json:"routes"`
}
```

### `RoutesSection`

Paths for built-in GitHub routes.

```go
type RoutesSection struct {
    Login    string `json:"login" default:"/auth/github/login"`
    Callback string `json:"callback" default:"/auth/github/callback"`
    Logout   string `json:"logout" default:"/auth/github/logout"`
}
```

### `State`

Server-side OAuth2 state record.

```go
type State struct {
    State     string
    Verifier  string
    ExpiresAt time.Time
}
```

- `State`: CSRF state token.
- `Verifier`: PKCE code verifier.
- `ExpiresAt`: Expiration timestamp.

### `MemoryStateStore`

Thread-safe in-memory `StateStore` for a single instance (capped at 10,000 entries).

#### Functions

- `NewMemoryStateStore() *MemoryStateStore`: Creates a new `MemoryStateStore`.

#### Methods on `MemoryStateStore`

- `Put(ctx context.Context, id string, st State) error`: Stores `st` and lazily evicts expired entries when full.
- `Take(ctx context.Context, id string) (State, bool, error)`: Atomically pops `st`, returning `false` if missing or expired.

### `Controller`

Built-in GitHub OAuth2 route controller (`login`, `callback`, `logout`). Implements `web.Routable`.

#### Functions

- `NewController(cfg *Section, store auth.Store, authCfg *auth.Section) (*Controller, error)`: Creates a `Controller`. Requires `authCfg.Mode == "stateful"`, non-empty `cfg.ClientID`, HTTPS `cfg.APIBase` (HTTP allowed only for localhost), and non-nil `store`.
- `NewControllerWithOptions(cfg *Section, store auth.Store, authCfg *auth.Section, opts ...Option) (*Controller, error)`: Same as `NewController` with additional `Option`s.

#### Methods on `Controller`

- `WithLogger(l *slog.Logger) *Controller`: Sets the controller logger (defaults to `slog.Default()`).
- `Routes(r *web.Router)`: Registers `GET` for `Login` and `Callback`, and `POST` for `Logout`.

## Types

### `Option`

```go
type Option func(*Controller)
```

- `WithStateStore(s StateStore) Option`: Sets a custom `StateStore` (e.g., Redis).

## Functions

- `Module() flecta.Component`: Returns a stateless `flecta.Component` bundling `Section` (`flecta.Path("github")`) and `NewController`.
- `Enable()`: Registers `Module()` once via `flecta.UseOnce`. Requires `web.Enable` and `auth.Enable` (stateful mode).
