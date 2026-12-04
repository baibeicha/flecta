# Package `password`

Import path: `github.com/flecta/flecta/auth/password`

Password hashing and verification using PBKDF2-SHA256, bcrypt, or argon2id. All encoders implement a common `Encoder` interface, and the encoded hash format embeds all parameters so they can be changed without migrating existing records.

## Constants

- `MaxPasswordBytes = 128`: Maximum password length in bytes accepted by all encoders. Longer inputs are rejected before hashing with `ErrPasswordTooLong`.

## Variables

- `ErrMismatch`: Returned when a password does not match (defined as `errors.New("password: mismatch")`).
- `ErrMalformed`: Returned when an encoded hash has an invalid format or out-of-bounds parameters.
- `ErrTooLong`: Returned by the bcrypt encoder/verifier when a password exceeds 72 bytes.
- `ErrPasswordTooLong`: Returned when a password exceeds `MaxPasswordBytes`.

## Interfaces

### `Encoder`

```go
type Encoder interface {
    Encode(password string) (string, error)
    Verify(password, encoded string) (bool, error)
}
```

- `Encode(password string) (string, error)`: Hashes `password` and returns the encoded string.
- `Verify(password, encoded string) (bool, error)`: Verifies `password` against `encoded` using constant-time comparison where applicable.

## Structs

### `Argon2Params`

Parameters for the argon2id encoder.

```go
type Argon2Params struct {
    Memory  uint32 // KiB
    Time    uint32 // iterations
    Threads uint8
    KeyLen  uint32
    SaltLen uint32
}
```

- `Memory`: Memory cost in KiB (max 1 GiB / `1 << 20` KiB).
- `Time`: Number of iterations (max 10).
- `Threads`: Parallelism factor (max 8).
- `KeyLen`: Derived key length in bytes (16..128).
- `SaltLen`: Salt length in bytes.

## Functions

### `PBKDF2`

```go
func PBKDF2(iterations int) Encoder
```

Returns a PBKDF2-HMAC-SHA256 `Encoder` with a 32-byte key and 16-byte salt. Defaults to `600_000` iterations if `iterations <= 0`. Values above `10_000_000` are clamped to `10_000_000`.

### `Bcrypt`

```go
func Bcrypt(cost int) Encoder
```

Returns a bcrypt `Encoder`. Defaults to cost `12` if `cost` is outside `[bcrypt.MinCost, bcrypt.MaxCost]`.

### `DefaultArgon2`

```go
func DefaultArgon2() Argon2Params
```

Returns recommended argon2id parameters: `Memory: 64 * 1024`, `Time: 3`, `Threads: 2`, `KeyLen: 32`, `SaltLen: 16`.

### `Argon2ID`

```go
func Argon2ID(p Argon2Params) Encoder
```

Returns an argon2id `Encoder`. Parameters outside safe bounds (`Memory == 0 || Memory > 1<<20`, `Time == 0 || Time > 10`, `Threads == 0 || Threads > 8`, `KeyLen < 16 || KeyLen > 128`, `SaltLen == 0`) are replaced with their `DefaultArgon2()` values.
