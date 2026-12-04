# Package `httpc`

Import path: `github.com/baibeicha/flecta/httpc`

Managed, resilient outbound HTTP client with typed JSON helpers, retries, secret redaction, and observability.

## Errors

- `ErrAbsoluteURL`: Returned when an absolute URL is passed to a client without `AllowAbsoluteURLs`.
- `ErrPathEscape`: Returned when a relative request URL escapes the configured `BaseURL` path.

## Configuration

### `Section`

Configuration section bound to `flecta.httpc`.

```go
type Section struct {
    Clients map[string]ClientConfig `json:"clients"`
}
```

### `ClientConfig`

```go
type ClientConfig struct {
    BaseURL           string            `json:"base_url" validate:"required"`
    Timeout           time.Duration     `json:"timeout" default:"10s"`
    Retries           int               `json:"retries" default:"0"`
    RetryWait         time.Duration     `json:"retry_wait" default:"100ms"`
    MaxRetryAfter     time.Duration     `json:"max_retry_after"`
    AllowHTTP         bool              `json:"allow_http"`
    AllowAbsoluteURLs bool              `json:"allow_absolute_urls"`
    AllowedHosts      []string          `json:"allowed_hosts"`
    Debug             bool              `json:"debug"`
    Headers           map[string]string `json:"headers"`
}
```

- `BaseURL`: Base URL for relative paths (`https://` required unless loopback or `AllowHTTP` is `true`).
- `Timeout`: Request timeout (default `10s`).
- `Retries`: Number of retry attempts for idempotent/replayable requests on transient errors or `429`/`5xx` (default `0`).
- `RetryWait`: Base exponential backoff wait (default `100ms`).
- `MaxRetryAfter`: Upper bound for `Retry-After` header delays.
- `AllowHTTP`: Allows `http://` `BaseURL` for non-loopback hosts.
- `AllowAbsoluteURLs`: Allows passing absolute URLs to `Get`/`Post`/etc.
- `AllowedHosts`: Required host allowlist (`host` or `host:port`) when `AllowAbsoluteURLs` is `true`.
- `Debug`: Includes a redacted response body snippet in `*Error.Error()`.
- `Headers`: Default headers (not sent to foreign hosts on absolute URLs).

## Types & Functions

### `Manager`

Holds named `*Client` instances built from `Section`.

#### `NewManager(cfg *Section, log *slog.Logger) (*Manager, error)`

Validates each client's `BaseURL`, applies defaults, and constructs a `*Manager`. Accepts `nil` or empty `Section`.

#### `(m *Manager) Client(name string) (*Client, error)`

Returns the named `*Client` or an error if not found.

#### `(m *Manager) Default() (*Client, error)`

Returns the client named `"default"` (or the sole client if only one exists).

### `Client`

Outbound HTTP client.

#### `(c *Client) WithHeader(key, value string) *Client`

Returns a shallow clone of `c` with an additional default header.

#### `(c *Client) WithTokenSource(fn func(context.Context) string) *Client`

Returns a shallow clone of `c` that sets `Authorization: Bearer <token>` per request using `fn`.

#### `(c *Client) Do(ctx context.Context, req *http.Request, out any) (*http.Response, error)`

Executes `req` with retries and observability, optionally decoding a JSON response into `out`. Non-2xx responses return `*Error`.

### Typed Helpers

- `Get[T any](ctx context.Context, c *Client, path string) (T, error)`
- `Post[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Put[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Patch[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Delete[T any](ctx context.Context, c *Client, path string) (T, error)`

### `Error`

```go
type Error struct {
    Status int
    Code   string
    Body   []byte
    // contains filtered or unexported fields
}
```

- `(e *Error) Error() string`: Formats status, optional code, and optional redacted body snippet (when `Debug` is `true`).

### Observability

- `Event`:
  ```go
  type Event struct {
      Client   string
      Method   string
      URL      string
      Status   int
      Duration time.Duration
      Err      error
  }
  ```
- `Observer`:
  ```go
  type Observer interface {
      Observe(ctx context.Context, ev Event)
  }
  ```
- `RegisterObserver(o Observer)`: Registers a global observer (ignores `nil`).

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.httpc` and `NewManager`.

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
