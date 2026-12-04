# Package `web/cors`

Import path: `github.com/baibeicha/flecta/web/cors`

CORS middleware for `flecta/web`.

## Configuration

### `Section`

Configuration section bound to `flecta.cors`.

```go
type Section struct {
    AllowedOrigins   []string      `json:"allowed_origins"`
    AllowedMethods   []string      `json:"allowed_methods" default:"GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS"`
    AllowedHeaders   []string      `json:"allowed_headers" default:"Content-Type,Authorization"`
    ExposedHeaders   []string      `json:"exposed_headers"`
    AllowCredentials bool          `json:"allow_credentials" default:"false"`
    MaxAge           time.Duration `json:"max_age" default:"5m"`
}
```

- `AllowedOrigins`: List of allowed origins. Empty by default (CORS disabled). Supports:
  - `"*"` — any origin allowed (responds with `Access-Control-Allow-Origin: *`).
  - `"https://app.example.com"` — exact case-insensitive match.
  - `"https://*.example.com"` — wildcard pattern matching any subdomain depth; empty subdomain (`"https://.example.com"`) is rejected.
- `AllowedMethods`: HTTP methods allowed for CORS requests. Normalized to uppercase, deduplicated.
- `AllowedHeaders`: Request headers allowed in preflight. Normalized to canonical HTTP header keys, deduplicated.
- `ExposedHeaders`: Response headers exposed to the browser. Normalized to canonical HTTP header keys, deduplicated.
- `AllowCredentials`: Enables `Access-Control-Allow-Credentials: true`. Cannot be combined with `"*"` or an empty `AllowedOrigins`.
- `MaxAge`: Preflight cache duration (`Access-Control-Max-Age` in seconds).

## Errors

- `ErrWildcardCredentials`: Returned by `New` when `AllowCredentials` is `true` and `AllowedOrigins` contains `"*"`.
- `ErrCredentialsWithoutOrigins`: Returned by `New` when `AllowCredentials` is `true` and no explicit or wildcard-pattern origins are configured.
- `ErrInvalidOriginPattern`: Returned by `New` when an origin pattern contains more than one `"*"`.

## Types & Functions

### `CORS`

Compiled CORS configuration.

#### `New(cfg *Section) (*CORS, error)`

Compiles `Section` into a `*CORS` instance. If `cfg == nil`, uses default methods (`GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, `OPTIONS`), default headers (`Content-Type`, `Authorization`), `MaxAge` of `5m`, and empty `AllowedOrigins` (disabled).

#### `(c *CORS) MiddlewarePriority() int`

Returns `10` so CORS runs before other global middleware.

#### `(c *CORS) Middleware() web.Middleware`

Returns the `web.Middleware` handler. If `c == nil`, returns a no-op middleware.

Behavior:
- Always adds `Vary: Origin` to every response.
- Requests without an `Origin` header pass through unchanged.
- Disallowed `Origin` values: preflight (`OPTIONS` with `Access-Control-Request-Method`) returns `204 No Content` without CORS headers; non-preflight requests pass through without CORS headers.
- Allowed `Origin` values (validated as `http` or `https` `scheme://host[:port]` without userinfo, path, query, or fragment):
  - Preflight requests return `204 No Content` with `Access-Control-Allow-Origin`, `Access-Control-Allow-Methods`, `Access-Control-Allow-Headers`, optional `Access-Control-Allow-Credentials`, and optional `Access-Control-Max-Age`.
  - Actual requests set `Access-Control-Allow-Origin`, optional `Access-Control-Allow-Credentials`, and optional `Access-Control-Expose-Headers`, then call `next`.

### `Module() flecta.Component`

Returns a stateless `flecta.Component` registering `Section` at `flecta.cors` and `New` (`*CORS`).

### `Enable()`

Idempotently registers `Module()` via `flecta.UseOnce` (until `flecta.ResetRegistry` is called).
