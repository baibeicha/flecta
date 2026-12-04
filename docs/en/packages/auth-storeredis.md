# Package `storeredis`

Import path: `github.com/baibeicha/flecta/auth/storeredis`

Redis-backed session store, token revocation denylist, and DPoP replay cache for `flecta/auth`. Importing this package registers the `"redis"` store driver with `auth.RegisterStore`.

## Constants

- `DefaultPrefix = "flecta:session:"`: Default key prefix for sessions.
- `DefaultTTL = 24 * time.Hour`: Default session TTL.
- `DefaultAddr = "localhost:6379"`: Default Redis address.
- `DefaultReplayPrefix = "flecta:dpop:jti:"`: Default key prefix for `ReplayCache`.
- `DefaultReplayTTL = 10 * time.Minute`: Default TTL for `ReplayCache.Seen` when `ttl <= 0`.
- `DefaultRevokedPrefix = "flecta:auth:revoked:"`: Default key prefix for `Revoker`.

## Variables

- `ErrIndex`: Returned when updating the `subject -> sessions` index fails during `Put`, `Delete`, or `DeleteBySubject`.

## Interfaces

### `Client`

Minimal subset of `go-redis` required by `Store` (`*redis.Client` implements it).

```go
type Client interface {
    Get(ctx context.Context, key string) *redis.StringCmd
    Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
    Del(ctx context.Context, keys ...string) *redis.IntCmd
    SAdd(ctx context.Context, key string, members ...any) *redis.IntCmd
    SRem(ctx context.Context, key string, members ...any) *redis.IntCmd
    SMembers(ctx context.Context, key string) *redis.StringSliceCmd
    Expire(ctx context.Context, key string, ttl time.Duration) *redis.BoolCmd
}
```

### `ReplayClient`

Minimal subset of `go-redis` required by `ReplayCache` (`*redis.Client` implements it).

```go
type ReplayClient interface {
    SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
}
```

### `RevokerClient`

Minimal subset of `go-redis` required by `Revoker` (`*redis.Client` implements it).

```go
type RevokerClient interface {
    Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
    Del(ctx context.Context, keys ...string) *redis.IntCmd
    Exists(ctx context.Context, keys ...string) *redis.IntCmd
}
```

## Structs

### `Store`

Redis session store implementing `auth.Store` and `auth.SubjectStore`.

#### Functions

- `New(client Client, opts ...Option) *Store`: Creates a `Store` with `DefaultPrefix` and `DefaultTTL`.

#### Methods on `Store`

- `Get(ctx context.Context, id string) (*auth.Session, bool)`: Reads and unmarshals a session by ID.
- `Put(ctx context.Context, id string, sess *auth.Session) error`: Stores `sess` as JSON and adds `id` to the subject index.
- `Delete(ctx context.Context, id string) error`: Removes `id` from the subject index and deletes the session key.
- `DeleteBySubject(ctx context.Context, subject string) error`: Deletes all sessions for `subject` and removes the index key.
- `Close() error`: Closes the underlying Redis client if owned by `Store`.
- `Shutdown(context.Context) error`: Calls `Close()`.

### `ReplayCache`

Cross-instance DPoP `jti` replay cache implementing `dpop.ReplayStore`.

#### Functions

- `NewReplayCache(client ReplayClient, opts ...ReplayOption) *ReplayCache`: Creates a `ReplayCache` with `DefaultReplayPrefix`.

#### Methods on `ReplayCache`

- `Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)`: Atomically checks and records `jti` via `SET NX` with `ttl` (defaults to `DefaultReplayTTL` if `ttl <= 0`).

### `Revoker`

Cross-instance `jti` revocation denylist implementing `auth.Revoker`.

#### Functions

- `NewRevoker(client RevokerClient, opts ...RevokerOption) *Revoker`: Creates a `Revoker` with `DefaultRevokedPrefix`.

#### Methods on `Revoker`

- `Revoke(ctx context.Context, jti string, until time.Time) error`: Marks `jti` as revoked until `until` (or deletes it if `until` is in the past).
- `Revoked(ctx context.Context, jti string) (bool, error)`: Reports whether `jti` is currently revoked.

## Types

### `Option`

```go
type Option func(*Store)
```

- `WithPrefix(prefix string) Option`: Sets the session key prefix.
- `WithTTL(ttl time.Duration) Option`: Sets the default session TTL.

### `ReplayOption`

```go
type ReplayOption func(*ReplayCache)
```

- `WithReplayPrefix(p string) ReplayOption`: Sets the replay cache key prefix.

### `RevokerOption`

```go
type RevokerOption func(*Revoker)
```

- `WithRevokerPrefix(p string) RevokerOption`: Sets the revoker key prefix.
