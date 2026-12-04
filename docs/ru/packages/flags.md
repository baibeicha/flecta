# Пакет `flags`

`import "github.com/baibeicha/flecta/flags"`

Значения флагов приложения (feature flags, настройки окружения) из упорядоченного набора источников. Провайдеры перекрывают друг друга в порядке объявления (побеждает последний), поверх них действуют оверрайды `Set`. Ключи нормализуются (обрезаются пробелы, нижний регистр).

## Интерфейсы

### `Provider`
```go
type Provider interface {
	Bool(ctx context.Context, key string, def bool) bool
	String(ctx context.Context, key string, def string) string
	Int(ctx context.Context, key string, def int) int
	All(ctx context.Context) map[string]any
}
```
Источник значений флагов. Типизированные методы возвращают `def`, если ключ не найден или значение нельзя привести к запрошенному типу.

## Типы

### `Flags`
```go
type Flags struct { /* неэкспортируемые поля */ }
```
Потокобезопасный реестр флагов, объединяющий упорядоченные `Provider`, оверрайды в памяти и подписчиков. Реализует `Provider`.

#### Методы
- `func (f *Flags) Bool(ctx context.Context, key string, def bool) bool` — Возвращает значение ключа как `bool` или `def`.
- `func (f *Flags) String(ctx context.Context, key string, def string) string` — Возвращает значение ключа как `string` или `def`.
- `func (f *Flags) Int(ctx context.Context, key string, def int) int` — Возвращает значение ключа как `int` или `def`.
- `func (f *Flags) Set(key string, value any)` — Задаёт оверрайд в памяти (или снимает его при `value == nil`) и синхронно уведомляет подписчиков.
- `func (f *Flags) All(ctx context.Context) map[string]any` — Возвращает копию слияния всех провайдеров и оверрайдов с нормализованными ключами.
- `func (f *Flags) Subscribe(fn func(key string, value any))` — Регистрирует подписчика на вызовы `Set`.

### `Section`
```go
type Section struct {
	Values map[string]any `json:"values"`
}
```
Секция конфигурации, привязываемая к `flecta.flags`.

## Функции

- `func New(providers ...Provider) *Flags` — Создаёт `Flags`; последующие провайдеры перекрывают предыдущие (`nil` игнорируются).
- `func NewConfig(m map[string]any) Provider` — Создаёт провайдер-снапшот из `map[string]any` с нормализованными ключами.
- `func NewEnv(prefix string) Provider` — Создаёт провайдер из переменных окружения. Пустой `prefix` означает `FLECTA_FLAG_`; пользовательский префикс приводится к верхнему регистру с добавлением `_`.
- `func Module() flecta.Component` — Возвращает stateless-бандл `flecta` с секцией `flecta.flags` и `*Flags`.
- `func Enable()` — Идемпотентно регистрирует `Module()` в глобальном реестре `flecta` через `UseOnce`.
