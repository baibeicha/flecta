# cache/cached

Пакет `cached` (`github.com/baibeicha/flecta/cache/cached`) предоставляет кэширующий декоратор репозитория и функцию кэширования произвольных SELECT-запросов поверх `flecta/cache` и `flecta/db`.

Инвалидация основана на версиях тегов: любая запись вызывает `cache.Bump`, делая старые ключи нечитаемыми без поштучного удаления. Кэш работает в режиме best-effort (fail-open при ошибках кэша).

## Переменные

- `ErrNilRepo = errors.New("cached: nil repository")` — возвращается методами `Repository`, если передан `nil`-репозиторий.
- `ErrNilDB = errors.New("cached: nil db")` — возвращается функцией `Query`, если `db == nil`.

## Функции

- `func Query[T any](ctx context.Context, c cache.Cache, d *db.DB, tags []string, ttl time.Duration, query string, args ...any) ([]T, error)` — выполняет `d.Query[T]` и кэширует результат по ключу `VersionedKey(tags, HashKey(...))`. Пустой результат кэшируется как непустой срез `[]T{}`. При `c == nil` запрос выполняется напрямую без кэширования.

## Типы

### Repo

```go
type Repo[T any] interface {
	ByID(ctx context.Context, id any) (T, error)
	Insert(ctx context.Context, v *T) error
	Update(ctx context.Context, v *T) error
	Delete(ctx context.Context, id any) (int64, error)
}
```

### Repository

- `type Repository[T any] struct` — кэширующий декоратор репозитория одной таблицы.
- `func New[T any](repo Repo[T], c cache.Cache, table string, ttl time.Duration) *Repository[T]` — оборачивает `repo` кэшем `c`, используя `table` как тег версии. `ttl <= 0` заменяется на `cache.DefaultTTL`; при `c == nil` декоратор работает как passthrough.
- `func (r *Repository[T]) ByID(ctx context.Context, id any) (T, error)` — возвращает запись по первичному ключу, кэшируя успешный результат (ошибки не кэшируются).
- `func (r *Repository[T]) Insert(ctx context.Context, v *T) error` — вставляет `v` и вызывает `Bump` для `table` (best-effort).
- `func (r *Repository[T]) Update(ctx context.Context, v *T) error` — обновляет `v` и вызывает `Bump` для `table` (best-effort).
- `func (r *Repository[T]) Delete(ctx context.Context, id any) (int64, error)` — удаляет запись по первичному ключу и вызывает `Bump` для `table` (best-effort).
