# Package `client`

Import path: `github.com/baibeicha/flecta/auth/oidc/client`

OAuth2 client credentials, device authorization grant (RFC 8628), and token exchange (RFC 8693) pool for `flecta`. Performs OIDC discovery (`/.well-known/openid-configuration`), caches access tokens per named client, and optionally attaches DPoP proofs (RFC 9449).

## Variables

- `ErrNilSection`: Returned when `New` receives a `nil` `*Section`.
- `ErrNoIssuer`: Returned when a client config has an empty `Issuer`.
- `ErrUnknownClient`: Returned when looking up an unregistered client name.
- `ErrDiscovery`: Returned when OIDC discovery fails or returns invalid JSON.
- `ErrNoTokenEndpoint`: Returned when the discovery document lacks `token_endpoint`.
- `ErrNoDeviceEndpoint`: Returned when the discovery document lacks `device_authorization_endpoint`.
- `ErrNoDeviceCode`: Returned when the device authorization response lacks `device_code` or `WaitForToken` receives a nil/empty `DeviceCode`.
- `ErrNoSubjectToken`: Returned when `Exchange` is called with an empty `SubjectToken`.

## Structs

### `Config`

Configuration for a single OAuth2 client.

```go
type Config struct {
    Issuer       string        `json:"issuer" validate:"required"`
    ClientID     string        `json:"client_id" validate:"required"`
    ClientSecret config.Secret `json:"client_secret"`
    Scopes       []string      `json:"scopes"`
    DeviceScopes []string      `json:"device_scopes"`
    Audience     string        `json:"audience"`
}
```

- `Issuer`: OIDC issuer URL.
- `ClientID`: OAuth2 client ID.
- `ClientSecret`: OAuth2 client secret.
- `Scopes`: Scopes requested for client credentials (and fallback for device flow).
- `DeviceScopes`: Scopes requested for device authorization flow.
- `Audience`: Optional `audience` parameter.

### `Section`

Configuration section `flecta.oauthclients`.

```go
type Section struct {
    Clients map[string]Config `json:"clients"`
}
```

- `Clients`: Map of client name to `Config`.

### `DeviceCode`

Response from `device_authorization_endpoint` (RFC 8628 §3.2).

```go
type DeviceCode struct {
    DeviceCode              string
    UserCode                string
    VerificationURI         string
    VerificationURIComplete string
    ExpiresIn               time.Duration
    Interval                time.Duration
}
```

### `TokenExchange`

Parameters for RFC 8693 token exchange.

```go
type TokenExchange struct {
    SubjectToken       string
    SubjectTokenType   string
    Resource           string
    Audience           string
    Scopes             []string
    RequestedTokenType string
    ActorToken         string
    ActorTokenType     string
}
```

- `SubjectToken`: Token to exchange (required).
- `SubjectTokenType`: Defaults to `urn:ietf:params:oauth:token-type:access_token`.
- `Resource`: Optional target resource URI.
- `Audience`: Optional target audience.
- `Scopes`: Optional requested scopes.
- `RequestedTokenType`: Optional requested token type URI.
- `ActorToken`: Optional actor token for delegation.
- `ActorTokenType`: Optional actor token type URI.

### `Clients`

Pool of named OAuth2 clients with shared discovery cache and per-client token cache.

#### Functions

- `New(ctx context.Context, cfg *Section, opts ...Option) (*Clients, error)`: Initializes all clients in `cfg` and discovers endpoints for each unique issuer.

#### Methods on `Clients`

- `Token(ctx context.Context, name string) (string, error)`: Returns a cached or newly fetched access token for `name` (refreshes when within 30s of expiry).
- `Transport(name string) http.RoundTripper`: Returns an `http.RoundTripper` that injects `Authorization: Bearer <token>` (or `Authorization: DPoP <token>` + `DPoP` proof when `WithDPoP` is set). On `401 Unauthorized`, invalidates the cached token and retries once.
- `HTTPClient(name string) *http.Client`: Returns `&http.Client{Transport: c.Transport(name)}`.
- `DeviceAuthorization(ctx context.Context, name string) (*DeviceCode, error)`: Starts a device authorization grant (RFC 8628).
- `WaitForToken(ctx context.Context, name string, dc *DeviceCode) (*oauth2.Token, error)`: Polls the token endpoint until the user authorizes `dc`, it expires, or `ctx` is canceled. Handles `authorization_pending` and `slow_down`.
- `Exchange(ctx context.Context, name string, req TokenExchange) (*oauth2.Token, error)`: Performs an RFC 8693 token exchange.

## Types

### `Option`

```go
type Option func(*Clients)
```

- `WithDPoP(key *dpop.Key) Option`: Enables DPoP (RFC 9449) for all clients in the pool.

## Functions

- `Module() flecta.Component`: Returns a stateless `flecta.Component` bundling `Section` (`flecta.Path("oauthclients")`) and `*Clients`.
- `Enable()`: Registers `Module()` once via `flecta.UseOnce`.
