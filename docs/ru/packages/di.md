# Пакет `di`

`import "github.com/baibeicha/flecta/di"`

DI-контейнер: валидация графа компонентов, топологическая сортировка, управление жизненным циклом (`Init`/`Shutdown`), декораторы и scope-контейнеры.

## Ошибки

- `ErrNotFound` — Компонент не найден и реализатор не выводится однозначно.
- `ErrAmbiguous` — Несколько реализаторов, и ни один не помечен `Primary`.
- `ErrCycle` — Обнаружен цикл зависимостей.
- `ErrPrivate` — Компонент существует, но приватен для другого пакета.
- `ErrDuplicate` — Ключ зарегистрирован дважды без `Override`.
- `ErrInvalid` — Некорректное определение провайдера или декоратора.
- `ErrBuild` — Ошибка создания компонента или вызова `Init`.
- `ErrNotBuilt` — Контейнер ещё не собран.
- `ErrScopedLookup` — Scoped-компонент запрошен у корневого контейнера вместо `Scope`.
- `ErrScopeViolation` — Синглтон зависит от scoped-компонента.
- `ErrScopeClosed` — Scope уже закрыт.

## Интерфейсы

### `ResolveOption`
```go
type ResolveOption interface{ isResolveOption() }
```
Опция для `Resolve` и `ResolveInto` (имя, группа, optional).

### `Resolver`
```go
type Resolver interface {
	ResolveInto(dst any, opts ...ResolveOption) error
	Validate() error
}
```
Негенерик-интерфейс резолва (реализуется `*Container`).

## Типы

### `Key`
```go
type Key struct {
	Type  reflect.Type
	Name  string
	Group string
}
```
Композитный ключ узла графа.
- `func (k Key) String() string` — Форматирует ключ как `Type#Name[Group]`.

### `Site`
```go
type Site struct {
	File string
	Line int
	Func string
}
```
Место регистрации компонента в исходном коде.
- `func (s Site) String() string` — Форматирует как `File:Line` или `<unknown>`.

### `Diagnostic`
```go
type Diagnostic struct {
	Kind  error
	Chain []Key
	Sites []Site
	Hint  string
	Err   error
}
```
Структурированная ошибка графа: вид, цепочка зависимостей, места регистрации и подсказка.
- `func (d *Diagnostic) Error() string`
- `func (d *Diagnostic) Unwrap() []error`

### `In` и `Out`
```go
type In struct{}
type Out struct{}
```
Маркерные структуры для встраивания в параметры (`In`) и результаты (`Out`) конструкторов. Поля `In` поддерживают теги `name`, `group` и `optional:"true"`. Поля `Out` поддерживают теги `name` и `group`.

### `Provider`
```go
type Provider struct {
	Ctor     any
	Value    any
	Type     reflect.Type
	Name     string
	Group    string
	As       []reflect.Type
	Private  bool
	Primary  bool
	Scoped   bool
	Override bool
	Site     Site
	Pkg      string
}
```
Определение одного компонента (`Ctor`, `Value` и `Type` взаимоисключимы).

### `Decorator`
```go
type Decorator struct {
	Fn      any
	Name    string
	Group   string
	Private bool
	Site    Site
	Pkg     string
}
```
Определение декоратора компонента (`Fn` должен иметь сигнатуру `func(T) T` или `func(T) (T, error)`).

### `ValueResolver`
```go
type ValueResolver func(expr string, typ reflect.Type) (reflect.Value, error)
```
Функция для резолва `value`-тегов структуры в типизированные значения.

### `Container`
```go
type Container struct { /* неэкспортируемые поля */ }
```
Контейнер графа компонентов.

#### Методы
- `func (c *Container) UseValues(fn ValueResolver)` — Подключает резолвер `value`-тегов.
- `func (c *Container) Provide(p Provider) error` — Регистрирует провайдер компонента.
- `func (c *Container) Decorate(d Decorator) error` — Регистрирует декоратор компонента.
- `func (c *Container) Has(k Key) bool` — Проверяет, зарегистрирован ли ключ.
- `func (c *Container) Validate() error` — Валидирует граф (декораторы, циклы, отсутствующие/неоднозначные зависимости) без сборки.
- `func (c *Container) Build(ctx context.Context) error` — Валидирует граф и собирает все не-scoped компоненты в топологическом порядке.
- `func (c *Container) Start(ctx context.Context) error` — Вызывает `Init(context.Context) error` у собранных компонентов, реализующих этот метод.
- `func (c *Container) Close(ctx context.Context) error` — Вызывает `Shutdown(context.Context) error` в обратном порядке сборки.
- `func (c *Container) NewScope(ctx context.Context) *Scope` — Создаёт дочерний `Scope` для per-request/tenant компонентов.
- `func (c *Container) Resolve[T any]() (T, error)` — Резолвит компонент типа `T`.
- `func (c *Container) ResolveAll[T any]() ([]T, error)` — Резолвит все компоненты, совместимые с `T`.
- `func (c *Container) ResolveInto(dst any, opts ...ResolveOption) error` — Резолвит компонент в указатель `dst`.
- `func (c *Container) All() []any` — Возвращает все собранные экземпляры компонентов.
- `func (c *Container) Graph() string` — Возвращает текстовое представление графа зависимостей.

### `Scope`
```go
type Scope struct { /* неэкспортируемые поля */ }
```
Дочерний контейнер со своим кешем `Scoped`-компонентов.

#### Методы
- `func (s *Scope) Resolve[T any]() (T, error)` — Резолвит компонент из кеша scope или родительского контейнера.
- `func (s *Scope) ResolveInto(dst any, opts ...ResolveOption) error` — Резолвит компонент в `dst`.
- `func (s *Scope) Close(ctx context.Context) error` — Вызывает `Shutdown` у scoped-компонентов в обратном порядке сборки.

## Функции

- `func New() *Container` — Создаёт пустой `Container`.
- `func WithName(name string) ResolveOption` — Резолвит компонент по имени.
- `func WithGroup(group string) ResolveOption` — Резолвит компонент по группе.
- `func Optional() ResolveOption` — Разрешает отсутствие компонента без возврата `ErrNotFound`.
- `func Resolve[T any](r Resolver, opts ...ResolveOption) (T, error)` — Типизированная обёртка над `Resolver.ResolveInto`.
