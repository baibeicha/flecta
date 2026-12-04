# Package `config/vault`

Import path: `github.com/baibeicha/flecta/config/vault`

HashiCorp Vault KV (v1 and v2) configuration provider for `flecta/config`. Uses only the Go standard library (`net/http`, `encoding/json`) with no external Vault SDK dependency.

## Constants

- `DefaultMount = "secret"` — default KV engine mount path.
- `DefaultKVVersion = 2` — default KV engine version.
- `DefaultTimeout = 5 * time.Second` — default per-request HTTP timeout.
- `DefaultWatchInterval = 30 * time.Second` — default polling interval for `Watch`.

## Variables

Sentinel errors matched via `errors.Is`:

- `ErrNotFound` — secret not found (HTTP 404 or null `data`).
- `ErrForbidden` — permission denied (HTTP 403).
- `ErrUnauthorized` — missing or invalid token (HTTP 401).
- `ErrClosed` — client has been closed via `Close`.

## Types

### `Section`

Configuration section bound at `flecta.vault`:

```go
type Section struct {
	Addr          string        `json:"addr" validate:"required"`
	Token         config.Secret `json:"token"`
	Mount         string        `json:"mount" default:"secret"`
	Path          string        `json:"path" validate:"required"`
	KVVersion     int           `json:"kv_version" default:"2"`
	Timeout       time.Duration `json:"timeout" default:"5s"`
	WatchInterval time.Duration `json:"watch_interval" default:"30s"`
	AllowHTTP     bool          `json:"allow_http"`
}
```

- `Addr` — Vault address (defaults to `https` scheme if omitted; `http://` is allowed only for loopback or when `AllowHTTP` is `true`).
- `Token` — Vault token, sent only in the `X-Vault-Token` header.
- `Mount` — KV engine mount path.
- `Path` — default secret path used when `Get` or `Watch` is called with an empty `path`.
- `KVVersion` — KV engine version (`1` or `2`).
- `Timeout` — timeout for a single HTTP request.
- `WatchInterval` — polling interval for `Watch`.
- `AllowHTTP` — allows plaintext `http://` for non-loopback addresses.

#### Methods

- `func (s *Section) Validate() error` — validates `KVVersion` is `0`, `1`, or `2`.

### `Option`

```go
type Option func(*options)
```

Configures `Client` beyond `Section`.

### `Client`

```go
type Client struct {
	// unexported fields
}
```

Thread-safe Vault KV HTTP client. Wraps `CheckRedirect` to prevent cross-host redirects from leaking `X-Vault-Token`, and limits response bodies to 4 MiB.

#### Methods

- `func (c *Client) Get(ctx context.Context, path string) (map[string]any, error)` — fetches secret fields at `path` (or `Section.Path` if empty).
- `func (c *Client) Props(ctx context.Context, path string) (*config.Props, error)` — fetches secret at `path` and returns a `*config.Props` view over its fields.
- `func (c *Client) Bind(ctx context.Context, path string, dst any) error` — fetches secret at `path` and decodes it into `dst` via strict `Props.Bind` (no default tags or `Validate`).
- `func (c *Client) Watch(ctx context.Context, path string, fn func(map[string]any)) error` — polls `path` at `WatchInterval` and invokes `fn` on initial fetch and whenever the secret map changes (`reflect.DeepEqual`). Blocks until `ctx` is canceled or a request fails.
- `func (c *Client) Close() error` — idempotently closes the client and its idle HTTP connections. Subsequent calls return `ErrClosed`.
- `func (c *Client) Shutdown(context.Context) error` — implements the `flecta` lifecycle contract by calling `Close()`.

### `Error`

```go
type Error struct {
	StatusCode int
	Method     string
	Path       string
	Messages   []string
}
```

Returned when Vault responds with a non-200 HTTP status.

#### Methods

- `func (e *Error) Error() string` — formats method, path, HTTP status, and Vault error messages if present.
- `func (e *Error) Is(target error) bool` — matches `StatusCode` against `ErrNotFound` (404), `ErrForbidden` (403), and `ErrUnauthorized` (401).

## Functions

- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundling `Section` at `flecta.vault` and `*Client` (`New`).
- `func Enable()` — idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry`).
- `func WithHTTPClient(hc *http.Client) Option` — overrides the underlying `*http.Client` (clones it and wraps `CheckRedirect` with host-change protection).
- `func WithWatchInterval(d time.Duration) Option` — overrides `Section.WatchInterval`.
- `func New(cfg *Section) (*Client, error)` — creates a `Client` from `Section` without making network calls.
- `func NewWithOptions(cfg *Section, opts ...Option) (*Client, error)` — creates a `Client` from `Section` with `Option`s.
