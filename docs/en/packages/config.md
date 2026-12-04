# Package `config`

Import path: `github.com/baibeicha/flecta/config`

Core configuration loader, placeholder resolver (`${VAR:default}`), typed `Props` view, `Secret` masking, struct validation (`required`, `min`, `max`, `oneof`), and pluggable format decoders (JSON built-in).

## Variables

- `ErrNotImplemented` — sentinel error `"config: not implemented"`.

## Interfaces

- `Decoder` — `Name() string`, `Decode(data []byte) (any, error)` for configuration format drivers.
- `Validator` — `Validate() error` for custom section validation invoked by `Loader`.

## Types

### `Secret`

```go
type Secret string
```

String type for sensitive values. Masks itself as `"[REDACTED]"` in `String()`, `GoString()`, `LogValue()`, `MarshalJSON()`, and `MarshalText()`.

#### Methods

- `func (s Secret) Reveal() string` — returns the underlying plaintext string.
- `func (s Secret) String() string` — returns `"[REDACTED]"`.
- `func (s Secret) GoString() string` — returns `"[REDACTED]"`.
- `func (s Secret) LogValue() slog.Value` — returns `slog.StringValue("[REDACTED]")`.
- `func (s Secret) MarshalJSON() ([]byte, error)` — returns `"[REDACTED]"`.
- `func (s Secret) MarshalText() ([]byte, error)` — returns `"[REDACTED]"`.
- `func (s *Secret) UnmarshalText(b []byte) error` — unmarshals plaintext into `*s`.
- `func (s *Secret) UnmarshalJSON(b []byte) error` — unmarshals JSON string into `*s`.
- `func (s Secret) IsZero() bool` — reports whether `s == ""`.

### `JSONDecoder`

```go
type JSONDecoder struct{}
```

Built-in JSON `Decoder`.

- `func (JSONDecoder) Name() string` — returns `"json"`.
- `func (JSONDecoder) Decode(data []byte) (any, error)` — decodes JSON bytes.

### `Section`

```go
type Section struct {
	Path   string
	Type   reflect.Type
	Target any
}
```

Describes a registered configuration section for `Loader`.

### `Option`

```go
type Option func(*Loader)
```

Configures `Loader`.

### `Loader`

```go
type Loader struct {
	// unexported fields
}
```

Loads, merges, resolves placeholders, decodes, and validates configuration sections.

#### Methods

- `func (l *Loader) Register(s Section) error` — registers a configuration section.
- `func (l *Loader) Load(ctx context.Context) error` — loads files, profiles, and overrides, resolves placeholders, decodes into registered sections, and validates them.
- `func (l *Loader) Props() *Props` — returns the loaded `*Props` tree.
- `func (l *Loader) ResolveValue(expr string, t reflect.Type) (reflect.Value, error)` — resolves a placeholder expression into `t`.
- `func (l *Loader) WriteExample(w io.Writer) error` — writes an example configuration based on registered sections and `default` tags.
- `func (l *Loader) Dump(w io.Writer) error` — writes the loaded configuration with `Secret`s and sensitive keys redacted.

### `LoadError` & `SectionError`

- `LoadError` (`Errors []error`) — aggregates errors from `Loader.Load`; implements `Error() string` and `Unwrap() []error`.
- `SectionError` (`Path string`, `Errs []error`) — aggregates per-section decode/validation errors; implements `Error() string` and `Unwrap() []error`.

### `Props`

```go
type Props struct {
	// unexported fields
}
```

Typed, path-based view over a configuration tree.

#### Methods

- `func (p *Props) Get[T any](path string) (T, error)` — retrieves and converts the value at `path` to `T`.
- `func (p *Props) GetOr[T any](path string, def T) (T, error)` — returns `def` if `path` is missing.
- `func (p *Props) MustGet[T any](path string) T` — panics on error.
- `func (p *Props) Sub(path string) *Props` — returns a sub-view rooted at `path`.
- `func (p *Props) Bind(path string, dst any) error` — strictly decodes `path` into `dst`.
- `func (p *Props) Has(path string) bool` — reports whether `path` exists.
- `func (p *Props) Keys(prefix string) []string` — lists keys under `prefix`.
- `func (p *Props) Lookup(path string) (any, bool)` — returns raw value at `path`.
- `func (p *Props) Dump(w io.Writer) error` — writes the redacted tree to `w`.

## Functions

- `func JSON() Decoder` — returns `JSONDecoder{}`.
- `func RegisterDecoder(ext string, d Decoder)` — globally registers a `Decoder` for file extension `ext`.
- `func DecoderFor(ext string) (Decoder, bool)` — looks up a registered `Decoder` by extension.
- `func New(opts ...Option) *Loader` — creates a `Loader`.
- `func WithFile(path string) Option` — adds a config file path.
- `func WithProfile(names ...string) Option` — adds profile names.
- `func Set(path string, v any) Option` — sets a programmatic override at `path`.
- `func Lenient() Option` — disables strict unknown-field errors.
- `func WithLogger(logger *slog.Logger) Option` — sets a logger for `Loader`.
- `func WithDecoder(ext string, d Decoder) Option` — registers a `Decoder` on this `Loader` instance.
- `func NewProps(root map[string]any) *Props` — wraps a `map[string]any` in `*Props`.
- `func ConvertString(s string, t reflect.Type) (reflect.Value, error)` — converts string `s` to `t`.
- `func ValidateStruct(v any) error` — validates struct `v` using `validate` tags (`required`, `min`, `max`, `oneof`) and `Validator`.
