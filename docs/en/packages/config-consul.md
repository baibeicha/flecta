# Package `config/consul`

Import path: `github.com/baibeicha/flecta/config/consul`

Consul KV configuration provider for `flecta/config`. Uses only the Go standard library (`net/http`, `encoding/json`) with no dependency on `hashicorp/consul/api`.

## Constants

- `DefaultAddr = "http://127.0.0.1:8500"` — default Consul HTTP API address.
- `DefaultPrefix = "flecta"` — default KV prefix.
- `DefaultTimeout = 5 * time.Second` — default per-request HTTP timeout.

## Variables

Sentinel errors matched via `errors.Is`:

- `ErrNotFound` — key not found (HTTP 404) or empty list response.
- `ErrForbidden` — permission denied (HTTP 403).
- `ErrUnauthorized` — missing or invalid token (HTTP 401).
- `ErrClosed` — client has been closed via `Close`.

## Types

### `Section`

Configuration section bound at `flecta.consul`:

```go
type Section struct {
	Addr       string        `json:"addr" default:"http://127.0.0.1:8500"`
	Token      config.Secret `json:"token"`
	Prefix     string        `json:"prefix" default:"flecta"`
	Datacenter string        `json:"datacenter"`
	Timeout    time.Duration `json:"timeout" default:"5s"`
}
```

- `Addr` — Consul HTTP API address (`http` or `https`; scheme defaults to `http` if omitted).
- `Token` — Consul ACL token, sent only in the `X-Consul-Token` header.
- `Prefix` — KV root prefix used by `Get` and `List`.
- `Datacenter` — Consul datacenter (`dc` query parameter); empty uses the agent's datacenter.
- `Timeout` — timeout for a single HTTP request.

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

Thread-safe Consul KV HTTP client. By default, refuses cross-host redirects to prevent leaking `X-Consul-Token`, and limits response bodies to 16 MiB.

#### Methods

- `func (c *Client) Get(ctx context.Context, key string) (map[string]any, error)` — reads `<Prefix>/<key>` via `GET /v1/kv/...`. If the decoded value is a JSON object, returns it directly; otherwise wraps the value under the last path segment of the key. Empty/null values become `""`.
- `func (c *Client) List(ctx context.Context, prefix string) (map[string]any, error)` — recursively reads keys under `<Prefix>/<prefix>/` (`?recurse`). Returns a map with keys relative to the list root. Directory keys (ending in `/`) and the exact root key are skipped. Returns `ErrNotFound` if empty.
- `func (c *Client) Close() error` — idempotently closes the client and its idle HTTP connections. Subsequent `Get`/`List` calls return `ErrClosed`.
- `func (c *Client) Shutdown(context.Context) error` — implements the `flecta` lifecycle contract by calling `Close()`.

### `Error`

```go
type Error struct {
	StatusCode int
	Method     string
	Path       string
}
```

Returned when Consul responds with a non-200 HTTP status. Response body is omitted from the error message.

#### Methods

- `func (e *Error) Error() string` — formats method, path, and HTTP status code/text.
- `func (e *Error) Is(target error) bool` — matches `StatusCode` against `ErrNotFound` (404), `ErrForbidden` (403), and `ErrUnauthorized` (401).

## Functions

- `func Module() flecta.Component` — returns a stateless `flecta.Component` bundling `Section` at `flecta.consul` and `*Client` (`New`).
- `func Enable()` — idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry`).
- `func WithHTTPClient(hc *http.Client) Option` — overrides the underlying `*http.Client` (request timeout is still governed by `Section.Timeout`).
- `func New(cfg *Section) (*Client, error)` — creates a `Client` from `Section` without making network calls.
- `func NewWithOptions(cfg *Section, opts ...Option) (*Client, error)` — creates a `Client` from `Section` with `Option`s. Zero `Addr`, `Prefix`, and `Timeout` fall back to defaults.
