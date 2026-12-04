# Package `dpop`

Import path: `github.com/baibeicha/flecta/auth/oidc/dpop`

DPoP (Demonstrating Proof-of-Possession, RFC 9449) proof generation on the client and verification on the resource server using ECDSA P-256 (`ES256`).

## Variables

Proof parsing and verification errors (wrapped with `%w`, checkable with `errors.Is`):
- `ErrMalformed`: Proof is not a valid compact JWT.
- `ErrAlgorithm`: Header `alg` is not `ES256`.
- `ErrProofType`: Header `typ` is not `dpop+jwt`.
- `ErrJWK`: Header `jwk` is missing, malformed, not P-256, or contains private members.
- `ErrSignature`: ES256 signature verification failed.
- `ErrMethod`: Claim `htm` does not match the request HTTP method.
- `ErrURL`: Claim `htu` does not match the normalized request URL (`scheme+host+path`).
- `ErrIssuedAt`: Claim `iat` is missing or outside the allowed `MaxAge` window.
- `ErrJTI`: Claim `jti` is missing, empty, or exceeds 128 bytes.
- `ErrReplay`: Proof with the same `jti` was already verified.
- `ErrAth`: Claim `ath` is missing or does not match the access token hash.
- `ErrTokenRequired`: Access token was not provided in a server-side path (`VerifyWithToken` / `VerifyWithTokenContext`).
- `ErrTokenBinding`: `cnf.jkt` in token claims is missing or does not match the key thumbprint.

## Interfaces

### `ReplayStore`

Shared cache of used `jti` values (e.g., Redis) for cross-instance replay protection.

```go
type ReplayStore interface {
    Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)
}
```

- `Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)`: Returns `true` if `jti` was already seen; otherwise atomically records it for `ttl` and returns `false`.

## Structs

### `Key`

Immutable, goroutine-safe client DPoP key (ECDSA P-256, `ES256`).

#### Functions

- `GenerateKey() (*Key, error)`: Generates a new P-256 key.
- `KeyFromPEM(pemBytes []byte) (*Key, error)`: Parses an EC P-256 private key from a PKCS#8 (`PRIVATE KEY`) or SEC 1 (`EC PRIVATE KEY`) PEM block.

#### Methods on `Key`

- `Thumbprint() string`: Returns the RFC 7638 JWK thumbprint (`base64url(SHA-256(canonical JWK))`), or `""` if nil.
- `Proof(ctx context.Context, method, rawURL, accessToken string) (string, error)`: Creates a `dpop+jwt` proof for `method` and `rawURL`. Includes `ath = base64url(SHA-256(accessToken))` if `accessToken` is non-empty.

### `Verifier`

Verifies DPoP proofs and tracks `jti` values to prevent replay. Safe for concurrent use; zero value is usable.

#### Functions

- `NewVerifier(opts ...VerifierOption) *Verifier`: Creates a `Verifier` with a `5m` `iat` window, system clock, and the global `ReplayStore` (if configured via `UseReplayStore`) or an in-memory cache.

#### Methods on `Verifier`

- `Verify(method, rawURL, proof string) (string, error)`: Verifies the proof and returns the RFC 7638 thumbprint of `header.jwk`. Checks `ath` only if `WithAccessToken` was set.
- `VerifyContext(ctx context.Context, method, rawURL, proof string) (string, error)`: Context-aware variant of `Verify`.
- `VerifyWithToken(method, rawURL, proof, accessToken string) (string, error)`: Verifies the proof and requires `ath` to match `accessToken`. Returns `ErrTokenRequired` if `accessToken` is empty.
- `VerifyWithTokenContext(ctx context.Context, method, rawURL, proof, accessToken string) (string, error)`: Context-aware variant of `VerifyWithToken`.
- `VerifyBinding(method, rawURL, proof string) (string, error)`: Verifies the proof without checking `ath` (e.g., for token endpoint requests).
- `VerifyBindingContext(ctx context.Context, method, rawURL, proof string) (string, error)`: Context-aware variant of `VerifyBinding`.
- `VerifyAccessTokenBinding(jkt string, claims map[string]any) error`: Verifies that `claims["cnf"]["jkt"]` equals `jkt` using constant-time comparison.

## Types

### `VerifierOption`

```go
type VerifierOption func(*Verifier)
```

- `WithMaxAge(d time.Duration) VerifierOption`: Sets the maximum allowed `iat` skew (defaults to `5m` if non-positive).
- `WithClock(now func() time.Time) VerifierOption`: Overrides the clock function.
- `WithAccessToken(token string) VerifierOption`: Enables `ath` verification against `token`.
- `WithReplayStore(rs ReplayStore) VerifierOption`: Sets a custom `ReplayStore`.

## Functions

- `UseReplayStore(rs ReplayStore)`: Sets the default `ReplayStore` for new `Verifier` instances.
- `ReplayStoreConfigured() bool`: Reports whether a default `ReplayStore` has been configured via `UseReplayStore`.
- `ThumbprintJWK(jwk map[string]any) (string, error)`: Computes the RFC 7638 thumbprint of a public JWK (`EC`, `RSA`, or `oct`).
