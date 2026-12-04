# Package `web/openapi/clientgen`

Import path: `github.com/baibeicha/flecta/web/openapi/clientgen`

Deterministic Go typed HTTP client generator from an OpenAPI document (targeting `github.com/baibeicha/flecta/httpc`).

## Types & Functions

### `Options`

```go
type Options struct {
    Package    string
    ClientType string
}
```

- `Package`: Target Go package name (defaults to `"client"`).
- `ClientType`: Generated client struct name (defaults to `"Client"`).

### `Generate(doc map[string]any, opts Options) ([]byte, error)`

Generates formatted Go source code (`go/format`) for a typed HTTP client from an OpenAPI document `doc`. Returns an error on unknown `$ref`, unsupported schemas, or invalid documents.
