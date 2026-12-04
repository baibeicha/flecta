# Package `web/openapi`

Import path: `github.com/baibeicha/flecta/web/openapi`

OpenAPI 3.x specification generator from `web.Route` metadata, with JSON and YAML serialization.

## Types & Functions

### `Info`

```go
type Info struct {
    Title       string
    Version     string
    Description string
}
```

OpenAPI specification metadata.

### `SecurityScheme`

```go
type SecurityScheme struct {
    Type         string
    Description  string
    Name         string
    In           string
    Scheme       string
    BearerFormat string
}
```

OpenAPI security scheme definition.

### `Option`

```go
type Option func(*generator)
```

- `WithBearerAuth(description string) Option`: Adds a `bearerAuth` HTTP bearer JWT security scheme and global security requirement.
- `WithSecurityScheme(name string, scheme SecurityScheme) Option`: Registers a custom security scheme under `name`.
- `WithSecurityRequirement(name string, scopes ...string) Option`: Adds a global security requirement.

### `Generate(routes []*web.Route, info Info, opts ...Option) map[string]any`

Builds an OpenAPI specification document from registered `*web.Route` definitions, `Info`, and options.

### `Handler(routes []*web.Route, info Info, opts ...Option) any`

Returns a `web`-compatible handler serving the generated OpenAPI document as JSON.

### `HandlerYAML(routes []*web.Route, info Info, opts ...Option) any`

Returns a `web.Raw` handler serving the generated OpenAPI document as `application/yaml`.

### `Marshal(doc map[string]any) ([]byte, error)`

Serializes the OpenAPI document as JSON.

### `MarshalYAML(doc map[string]any) ([]byte, error)`

Serializes the OpenAPI document as sorted, 2-space-indented YAML.
