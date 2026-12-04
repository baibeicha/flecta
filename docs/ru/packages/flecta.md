# Пакет `flecta`

`import "github.com/baibeicha/flecta"`

Модульный фреймворк для веб-приложений и микросервисов. Выступает фасадом над подсистемами `di` (граф компонентов), `config` (секции, плейсхолдеры, `Props`) и `events` (внутрипроцессная шина событий).

## Интерфейсы

### `Component`
```go
type Component interface{ isComponent() }
```
Описание компонента в графе зависимостей.

### `Option`
```go
type Option interface{ isOption() }
```
Настройка приложения, передаваемая в `Run` или `New` рядом с компонентами.

### `Opt`
```go
type Opt interface{ isOpt() }
```
Опция компонента, передаваемая в конструкторы компонентов (`Of`, `Auto`, `Value`, `Config`, `Mock`, `Decorate`).

## Типы

### `App`
```go
type App struct { /* неэкспортируемые поля */ }
```
Экземпляр приложения: определения компонентов и собранный граф контейнера.

#### Методы
- `func (a *App) Build(ctx context.Context) error` — Выполняет фазы `Collect..Init`, загружает конфигурацию, собирает и запускает DI-контейнер, подписывает слушателей событий. Идемпотентен; повторный вызов возвращает ту же ошибку.
- `func (a *App) Close(ctx context.Context) error` — Выполняет Shutdown компонентов контейнера, дренаж шины событий и закрытие логгера. Идемпотентен.
- `func (a *App) Container() *di.Container` — Возвращает DI-контейнер для `Resolve`, `Validate` или `Graph`.
- `func (a *App) NewScope(ctx context.Context) *di.Scope` — Создаёт scope для per-request/tenant компонентов. Возвращает `nil`, если контейнер не собран.
- `func (a *App) Props() *config.Props` — Возвращает эффективную конфигурацию. Возвращает `nil`, если загрузчик не инициализирован.
- `func (a *App) WriteExample(w io.Writer) error` — Пишет шаблон конфига по секциям данного приложения.
- `func (a *App) DumpConfig(w io.Writer) error` — Загружает и пишет эффективный конфиг приложения с маскировкой секретов.

## Функции

### Регистрация компонентов
- `func Of(ctor any, opts ...Opt) Component` — Регистрирует компонент по конструктору.
- `func Auto[T any](opts ...Opt) Component` — Регистрирует компонент по типу структуры: поля заполняются тегами `inject`/`value`.
- `func Value[T any](v T, opts ...Opt) Component` — Регистрирует готовый инстанс под его точным типом `T`.
- `func Config[T any](opts ...Opt) Component` — Регистрирует секцию конфига под путём `flecta.<модуль>` (выводится из `T`, если не задан `Path`).
- `func Mock[T any](v T, opts ...Opt) Component` — Подменяет компонент: конструктор, инстанс или модификатор `func(*T)`.
- `func Decorate(fn any, opts ...Opt) Component` — Оборачивает уже зарегистрированный компонент: `func(T) T`.
- `func Module(items ...any) Component` — Объединяет компоненты и опции в stateless-бандл для передачи в `New`, `Run` или `Use`.

### Глобальный реестр и жизненный цикл
- `func Use(items ...any)` — Добавляет компоненты или опции в глобальный реестр (обычно из `init`).
- `func UseOnce(key any, items ...any)` — Идемпотентно добавляет элементы в глобальный реестр под ключом `key`. Повторные вызовы с тем же ключом игнорируются до вызова `ResetRegistry`.
- `func ResetRegistry()` — Очищает глобальный реестр и ключи `UseOnce` (для тестов).
- `func New(items ...any) *App` — Создаёт `*App` из глобального реестра и явных элементов.
- `func Run(items ...any) error` — Собирает приложение и блокируется до `SIGINT` или `SIGTERM`, затем закрывает его.
- `func WriteExample(w io.Writer) error` — Пишет шаблон конфига по глобально зарегистрированным секциям.
- `func DumpConfig(w io.Writer) error` — Пишет эффективный конфиг по глобально зарегистрированным секциям с маскировкой секретов.

### Опции компонентов (`Opt`)
- `func As[I any]() Opt` — Сужает набор интерфейсов, под которыми экспонируется компонент.
- `func Name(name string) Opt` — Задаёт идентификатор компонента в ключе.
- `func Primary() Opt` — Помечает реализацию как предпочитаемую для интерфейса.
- `func Private() Opt` — Ограничивает видимость пакетом регистрации.
- `func Group(name string) Opt` — Помещает результат в именованную группу.
- `func Path(path string) Opt` — Задаёт явный путь секции конфига вместо конвенции.
- `func NotListener() Opt` — Отключает авто-подписку на шину событий по методу `Handle(context.Context, E) error`.
- `func Scoped() Opt` — Делает компонент экземпляром на scope (per-request/tenant).

### Опции приложения (`Option`)
- `func WithConfig(path string) Option` — Задаёт путь к файлу конфига (перекрывает авто-дискавери).
- `func WithProfile(names ...string) Option` — Добавляет профили: `config.<profile>.json` поверх базового файла.
- `func Set(path string, v any) Option` — Добавляет программный оверрайд как последний слой конфига.
- `func Lenient() Option` — Отключает strict-режим (неизвестные ключи под `flecta` игнорируются).
- `func WithEvents(opts ...events.Option) Option` — Настраивает шину событий.
- `func WithLogger(l *slog.Logger) Option` — Подменяет логгер по умолчанию.
