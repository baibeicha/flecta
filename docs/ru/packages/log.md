# Пакет `log`

Путь импорта: `github.com/baibeicha/flecta/log`

Структурированное логирование поверх `log/slog` с цветным текстовым выводом, шаблонами, уровнями по модулям, передачей `request_id` через контекст, маскировкой секретов и ротацией файлов. Без внешних зависимостей.

## Константы

- `DefaultTemplate = "{time} {level} {module}{msg}{attrs}"` — шаблон текстового вывода по умолчанию.

## Типы

### `LogSection`

Секция конфигурации по пути `flecta.log`:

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

Настройки файлового вывода с ротацией по размеру (файл лога создаётся с правами `0600`, каталог — `0700`, gzip-бэкапы — `0600`):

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
	// неэкспортируемые поля
}
```

Текстовый `slog.Handler` с поддержкой шаблонов, ANSI-цветов и уровней по модулям.

#### Методы

- `func (h *Handler) Enabled(_ context.Context, l slog.Level) bool` — реализует `slog.Handler`.
- `func (h *Handler) Handle(ctx context.Context, r slog.Record) error` — реализует `slog.Handler`.
- `func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler` — реализует `slog.Handler`.
- `func (h *Handler) WithGroup(name string) slog.Handler` — реализует `slog.Handler`.

## Функции

- `func Default() LogSection` — возвращает конфигурацию `LogSection` по умолчанию.
- `func WithID(ctx context.Context, id string) context.Context` — сохраняет идентификатор запроса в `ctx`.
- `func ID(ctx context.Context) string` — извлекает идентификатор запроса из `ctx` (возвращает `""`, если `ctx == nil` или не задан).
- `func Module(l *slog.Logger, name string) *slog.Logger` — возвращает логгер с атрибутом `slog.String("module", name)` (при `l == nil` использует `slog.Default()`).
- `func New(cfg LogSection) (*slog.Logger, io.Closer, error)` — собирает `*slog.Logger` из `cfg`, открывает настроенные writer'ы, устанавливает его как `slog.Default()` и возвращает `io.Closer` для закрытия файлов.
- `func NewWithWriter(w io.Writer, cfg LogSection) (*slog.Logger, error)` — собирает `*slog.Logger` с явным `io.Writer` без изменения `slog.Default()`.
- `func NewHandler(w io.Writer, cfg LogSection, level slog.Level, mods map[string]slog.Level) (*Handler, error)` — создаёт `*Handler` напрямую.
