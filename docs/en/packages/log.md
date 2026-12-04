# Package `log`

Import path: `github.com/baibeicha/flecta/log`

Structured logging built on `log/slog` with colored text output, custom templates, per-module log levels, request ID context propagation, secret redaction, and file rotation. Zero external dependencies.

## Constants

- `DefaultTemplate = "{time} {level} {module}{msg}{attrs}"` — default text output template.

## Types

### `LogSection`

Configuration section bound at `flecta.log`:

```go
type LogSection struct {
	Level      string            `json:"level" default:"info" validate:"oneof=debug info warn error"`
	Format     string            `json:"format" default:"text" validate:"oneof=text json"`
	TimeFormat string            `json:"time_format" default:"15:04:05.000"`
	Template   string            `json:"template"`
	Color      *bool             `json:"color"`
	Source     bool              `json:"source" default:"false"`
	Stdout     bool              `json:"stdout" default:"true"`
	Modules    map[string]string `json:"modules"`
	File       *FileSection      `json:"file"`
}
```

### `FileSection`

File output configuration with size-based rotation (log files created with `0600` permissions, directories with `0700`, gzipped backups with `0600`):

```go
type FileSection struct {
	Path       string `json:"path"`
	MaxSizeMB  int    `json:"max_size_mb" default:"100"`
	MaxBackups int    `json:"max_backups" default:"5"`
	Compress   bool   `json:"compress" default:"true"`
}
```

### `Handler`

```go
type Handler struct {
	// unexported fields
}
```

Text `slog.Handler` supporting templates, ANSI colors, and per-module log levels.

#### Methods

- `func (h *Handler) Enabled(_ context.Context, l slog.Level) bool` — implements `slog.Handler`.
- `func (h *Handler) Handle(ctx context.Context, r slog.Record) error` — implements `slog.Handler`.
- `func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler` — implements `slog.Handler`.
- `func (h *Handler) WithGroup(name string) slog.Handler` — implements `slog.Handler`.

## Functions

- `func Default() LogSection` — returns the default `LogSection` configuration.
- `func WithID(ctx context.Context, id string) context.Context` — stores a request ID in `ctx`.
- `func ID(ctx context.Context) string` — retrieves the request ID from `ctx` (returns `""` if `ctx` is `nil` or unset).
- `func Module(l *slog.Logger, name string) *slog.Logger` — returns a logger with `slog.String("module", name)` attached (falls back to `slog.Default()` if `l` is `nil`).
- `func New(cfg LogSection) (*slog.Logger, io.Closer, error)` — builds a `*slog.Logger` from `cfg`, opens configured writers, sets it as `slog.Default()`, and returns an `io.Closer` for file handles.
- `func NewWithWriter(w io.Writer, cfg LogSection) (*slog.Logger, error)` — builds a `*slog.Logger` writing to `w` without modifying `slog.Default()`.
- `func NewHandler(w io.Writer, cfg LogSection, level slog.Level, mods map[string]slog.Level) (*Handler, error)` — constructs a `*Handler` directly.
