# Пакет `config`

Путь импорта: `github.com/baibeicha/flecta/config`

Загрузчик конфигурации, резолвер плейсхолдеров (`${VAR:default}`), типизированное представление `Props`, маскировка `Secret`, валидация структур (`required`, `min`, `max`, `oneof`) и подключаемые декодеры форматов (JSON встроен).

## Переменные

- `ErrNotImplemented` — сентинельная ошибка `"config: not implemented"`.

## Интерфейсы

- `Decoder` — `Name() string`, `Decode(data []byte) (any, error)` для драйверов форматов конфигурации.
- `Validator` — `Validate() error` для пользовательской валидации секций, вызываемой `Loader`.

## Типы

### `Secret`

```go
type Secret string
```

Строковый тип для чувствительных данных. Маскируется как `"[REDACTED]"` в `String()`, `GoString()`, `LogValue()`, `MarshalJSON()` и `MarshalText()`.

#### Методы

- `func (s Secret) Reveal() string` — возвращает исходную строку.
- `func (s Secret) String() string` — возвращает `"[REDACTED]"`.
- `func (s Secret) GoString() string` — возвращает `"[REDACTED]"`.
- `func (s Secret) LogValue() slog.Value` — возвращает `slog.StringValue("[REDACTED]")`.
- `func (s Secret) MarshalJSON() ([]byte, error)` — возвращает `"[REDACTED]"`.
- `func (s Secret) MarshalText() ([]byte, error)` — возвращает `"[REDACTED]"`.
- `func (s *Secret) UnmarshalText(b []byte) error` — декодирует текст в `*s`.
- `func (s *Secret) UnmarshalJSON(b []byte) error` — декодирует JSON-строку в `*s`.
- `func (s Secret) IsZero() bool` — проверяет, что `s == ""`.

### `JSONDecoder`

```go
type JSONDecoder struct{}
```

Встроенный JSON-декодер (`Decoder`).

- `func (JSONDecoder) Name() string` — возвращает `"json"`.
- `func (JSONDecoder) Decode(data []byte) (any, error)` — декодирует JSON-байты.

### `Section`

```go
type Section struct {
	Path   string
	Type   reflect.Type
	Target any
}
```

Описывает зарегистрированную секцию конфигурации для `Loader`.

### `Option`

```go
type Option func(*Loader)
```

Настраивает `Loader`.

### `Loader`

```go
type Loader struct {
	// неэкспортируемые поля
}
```

Загружает, объединяет, раскрывает плейсхолдеры, декодирует и валидирует секции конфигурации.

#### Методы

- `func (l *Loader) Register(s Section) error` — регистрирует секцию конфигурации.
- `func (l *Loader) Load(ctx context.Context) error` — загружает файлы, профили и оверрайды, раскрывает плейсхолдеры, декодирует в секции и валидирует их.
- `func (l *Loader) Props() *Props` — возвращает загруженное дерево `*Props`.
- `func (l *Loader) ResolveValue(expr string, t reflect.Type) (reflect.Value, error)` — разрешает выражение с плейсхолдером в тип `t`.
- `func (l *Loader) WriteExample(w io.Writer) error` — записывает пример конфигурации на основе зарегистрированных секций и тегов `default`.
- `func (l *Loader) Dump(w io.Writer) error` — записывает загруженную конфигурацию с маскировкой `Secret` и чувствительных ключей.

### `LoadError` и `SectionError`

- `LoadError` (`Errors []error`) — агрегирует ошибки `Loader.Load`; реализует `Error() string` и `Unwrap() []error`.
- `SectionError` (`Path string`, `Errs []error`) — агрегирует ошибки декодирования/валидации секции; реализует `Error() string` и `Unwrap() []error`.

### `Props`

```go
type Props struct {
	// неэкспортируемые поля
}
```

Типизированное представление дерева конфигурации с доступом по пути.

#### Методы

- `func (p *Props) Get[T any](path string) (T, error)` — получает и преобразует значение по пути `path` в `T`.
- `func (p *Props) GetOr[T any](path string, def T) (T, error)` — возвращает `def`, если `path` отсутствует.
- `func (p *Props) MustGet[T any](path string) T` — вызывает `panic` при ошибке.
- `func (p *Props) Sub(path string) *Props` — возвращает подпредставление с корнем в `path`.
- `func (p *Props) Bind(path string, dst any) error` — строго декодирует `path` в `dst`.
- `func (p *Props) Has(path string) bool` — проверяет наличие `path`.
- `func (p *Props) Keys(prefix string) []string` — возвращает список ключей под `prefix`.
- `func (p *Props) Lookup(path string) (any, bool)` — возвращает сырое значение по пути `path`.
- `func (p *Props) Dump(w io.Writer) error` — записывает маскированное дерево в `w`.

## Функции

- `func JSON() Decoder` — возвращает `JSONDecoder{}`.
- `func RegisterDecoder(ext string, d Decoder)` — глобально регистрирует `Decoder` для расширения `ext`.
- `func DecoderFor(ext string) (Decoder, bool)` — ищет зарегистрированный `Decoder` по расширению.
- `func New(opts ...Option) *Loader` — создаёт `Loader`.
- `func WithFile(path string) Option` — добавляет путь к файлу конфигурации.
- `func WithProfile(names ...string) Option` — добавляет имена профилей.
- `func Set(path string, v any) Option` — задаёт программный оверрайд по пути `path`.
- `func Lenient() Option` — отключает строгие ошибки для неизвестных полей.
- `func WithLogger(logger *slog.Logger) Option` — задаёт логгер для `Loader`.
- `func WithDecoder(ext string, d Decoder) Option` — регистрирует `Decoder` для данного экземпляра `Loader`.
- `func NewProps(root map[string]any) *Props` — оборачивает `map[string]any` в `*Props`.
- `func ConvertString(s string, t reflect.Type) (reflect.Value, error)` — преобразует строку `s` в тип `t`.
- `func ValidateStruct(v any) error` — валидирует структуру `v` по тегам `validate` (`required`, `min`, `max`, `oneof`) и интерфейсу `Validator`.
