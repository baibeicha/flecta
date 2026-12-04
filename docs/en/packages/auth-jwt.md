# Package `jwt`

Import path: `github.com/flecta/flecta/auth/jwt`

Minimal JWT implementation (HS256/384/512, RS256/384/512, ES256/384) built on the Go standard library. Supports key rotation via key sets and `kid` header selection.

## Types

### `Algorithm`

```go
type Algorithm string
```

Signing algorithm identifier.

## Constants

Supported algorithms:
- `HS256 Algorithm = "HS256"`
- `HS384 Algorithm = "HS384"`
- `HS512 Algorithm = "HS512"`
- `RS256 Algorithm = "RS256"`
- `RS384 Algorithm = "RS384"`
- `RS512 Algorithm = "RS512"`
- `ES256 Algorithm = "ES256"`
- `ES384 Algorithm = "ES384"`

Secret length requirement:
- `MinHMACSecretBytes = 32`: Minimum secret length in bytes for `HS256`, `HS384`, and `HS512`.

## Variables

Token verification errors:
- `ErrMalformed`: Token format or encoding is invalid.
- `ErrAlgorithm`: Token algorithm does not match any candidate key in the signer.
- `ErrBadSignature`: Signature verification failed.
- `ErrExpired`: Token `exp` claim is in the past (beyond leeway).
- `ErrNotYetValid`: Token `nbf` claim is in the future (beyond leeway).
- `ErrIssuer`: Token `iss` claim does not match the expected issuer.
- `ErrMissingIssuer`: Required `iss` claim is missing.
- `ErrMissingExpiry`: Required `exp` claim is missing.
- `ErrAudience`: Token `aud` claim does not contain any expected audience.
- `ErrUnknownKeyID`: Token header references a `kid` not present in the signer's key set.

## Structs

### `Claims`

Token payload.

```go
type Claims struct {
    Subject   string
    Issuer    string
    Audience  []string
    ExpiresAt time.Time
    NotBefore time.Time
    IssuedAt  time.Time
    AuthTime  time.Time
    ID        string
    Roles     []string
    Scopes    []string
    Extra     map[string]any
}
```

- `Subject`: `sub` claim.
- `Issuer`: `iss` claim.
- `Audience`: `aud` claim.
- `ExpiresAt`: `exp` claim (Unix timestamp).
- `NotBefore`: `nbf` claim (Unix timestamp).
- `IssuedAt`: `iat` claim (Unix timestamp).
- `AuthTime`: `auth_time` claim (Unix timestamp, OIDC session chain start time).
- `ID`: `jti` claim.
- `Roles`: `roles` claim.
- `Scopes`: `scopes` claim.
- `Extra`: Additional custom claims.

#### Methods on `Claims`

- `Validate(now time.Time, issuer string, leeway time.Duration, audience ...string) error`: Validates required claims (`iss` and `exp`) and time bounds (`exp`, `nbf`). If `issuer` is empty, any non-empty `iss` is accepted. If `audience` is non-empty, `Claims.Audience` must contain at least one matching value.

### `Key`

Key material for signing and verification.

```go
type Key struct {
    Algorithm  Algorithm
    Secret     []byte
    PrivatePEM []byte
    PublicPEM  []byte
    KeyID      string
}
```

- `Algorithm`: Signing algorithm (`HS*`, `RS*`, `ES*`).
- `Secret`: HMAC secret (must be at least `MinHMACSecretBytes` bytes for `HS*`).
- `PrivatePEM`: PEM-encoded RSA or ECDSA private key.
- `PublicPEM`: Optional PEM-encoded public key (derived from `PrivatePEM` if omitted).
- `KeyID`: Optional `kid` identifier; must be unique within a `Signer` key set.

### `Signer`

Signs and verifies JWTs. Supports multiple keys for key rotation: the first key signs new tokens, while all keys are used for verification.

#### Functions

- `NewSigner(k Key) (*Signer, error)`: Creates a `Signer` with a single key.
- `NewSignerKeys(keys ...Key) (*Signer, error)`: Creates a `Signer` from a key set. The first key is the primary signing key; remaining keys are verification-only. Rejects empty key sets, duplicate `KeyID` values, or HMAC secrets shorter than `MinHMACSecretBytes`.

#### Methods on `Signer`

- `Algorithm() Algorithm`: Returns the algorithm of the primary signing key, or `""` if nil.
- `Sign(c Claims) (string, error)`: Signs `c` using the primary key and includes `kid` in the header if set.
- `Verify(token string) (*Claims, error)`: Verifies the token signature and parses `Claims`. Selects the key by `kid` if present (returning `ErrUnknownKeyID` if not found), or tries all keys in the set if `kid` is absent. Does not validate time-based claims (call `Claims.Validate`).
