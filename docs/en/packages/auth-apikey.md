# Package `apikey`

Import path: `github.com/baibeicha/flecta/auth/apikey`

API key authentication for `flecta/web`. Keys use the format `flk_<id>_<secret>`, where `id` is a random 16-byte hex identifier and `secret` is 32 random bytes encoded in base64url without padding. Only the hex-encoded SHA-256 hash of the secret is stored; the plaintext secret is returned once by `Issue`.

The middleware populates `flecta/auth` scoped authorization (`auth.Set`) with priority `6` (before `auth` middleware), so keys work with `auth` rules and `web` gates (`HasRole`, `HasScope`).

## Variables

- `ErrNotFound`: Returned by `Store` when a key with the given ID is not found.
- `ErrExists`: Returned by `Store` when creating a key with an ID that already exists.

## Interfaces

### `Store`

Thread-safe storage for API keys.

```go
type Store interface {
    Create(ctx context.Context, k *Key, secret string) error
    GetByID(ctx context.Context, id string) (*Key, error)
    Revoke(ctx context.Context, id string) error
    List(ctx context.Context) ([]*Key, error)
}
```

- `Create(ctx context.Context, k *Key, secret string) error`: Persists a new key. Implementations may compute/verify the hash from `secret`, but must only store `Key.Hash` and never the plaintext secret.
- `GetByID(ctx context.Context, id string) (*Key, error)`: Retrieves a key by ID, or returns `ErrNotFound`.
- `Revoke(ctx context.Context, id string) error`: Marks a key as revoked, or returns `ErrNotFound`.
- `List(ctx context.Context) ([]*Key, error)`: Returns all stored keys.

## Structs

### `Key`

Stored API key metadata.

```go
type Key struct {
    ID        string
    Name      string
    Hash      string // sha256(secret), hex
    Roles     []string
    Scopes    []string
    ExpiresAt time.Time
    CreatedAt time.Time
    Revoked   bool
}
```

- `ID`: Random 128-bit hex identifier.
- `Name`: Human-readable key name.
- `Hash`: Lowercase hex SHA-256 digest of the secret.
- `Roles`: Roles assigned to the principal.
- `Scopes`: Scopes assigned to the principal.
- `ExpiresAt`: Expiration timestamp; zero value means no expiration.
- `CreatedAt`: Creation timestamp.
- `Revoked`: Whether the key has been revoked.

### `Section`

Configuration section `flecta.apikey`.

```go
type Section struct {
    Header string `json:"header" default:"X-API-Key"`
}
```

- `Header`: HTTP header name from which the API key is read (default `"X-API-Key"`).

### `Authenticator`

Issues and validates API keys. Implements `web.MiddlewareProvider`.

#### Functions

- `New(store Store, cfg *Section) (*Authenticator, error)`: Creates an `Authenticator`. `store` is required. If `cfg` is nil or `Header` is empty, defaults to `"X-API-Key"`. Validates that `Header` is a valid HTTP token.

#### Methods on `Authenticator`

- `Issue(ctx context.Context, name string, roles, scopes []string, ttl time.Duration) (id, secret string, err error)`: Generates a new key, stores its hash, and returns `id` and `secret`. A zero `ttl` creates a non-expiring key; a negative `ttl` returns an error.
- `MiddlewarePriority() int`: Returns `6` so the middleware runs before `auth`.
- `Middleware() web.Middleware`: Reads the key from `Section.Header`. Empty header passes the request through. Invalid, unknown, revoked, or expired keys return `401 Unauthorized` (`"invalid api key"`). Valid keys set the `auth.Principal` with subject `"apikey:" + id` and the key's roles, scopes, and expiration.

### `MemoryStore`

Thread-safe in-memory implementation of `Store`.

#### Functions

- `NewMemoryStore() Store`: Creates an empty `MemoryStore`.

#### Methods on `MemoryStore`

- `Create(ctx context.Context, k *Key, secret string) error`: Stores a copy of `k`, computing `Hash` from `secret` if `k.Hash` is empty. Returns `ErrExists` if the ID already exists.
- `GetByID(ctx context.Context, id string) (*Key, error)`: Returns a copy of the key, or `ErrNotFound`.
- `Revoke(ctx context.Context, id string) error`: Marks the key as revoked (idempotent), or returns `ErrNotFound`.
- `List(ctx context.Context) ([]*Key, error)`: Returns copies of all keys sorted by `CreatedAt`, then `ID`.

## Functions

### `Module`

```go
func Module() flecta.Component
```

Returns a stateless `flecta.Component` bundling `Section` (`flecta.Path("apikey")`), `NewMemoryStore`, and `New`.

### `Enable`

```go
func Enable()
```

Registers `Module()` once via `flecta.UseOnce`.
