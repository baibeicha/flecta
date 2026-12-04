# Пакет `repo`

`import "github.com/baibeicha/flecta/db/qb/repo"`

Пакет `repo` предоставляет тонкий типобезопасный репозиторий таблицы поверх `flecta/db` и `db/qb`. Метаданные структуры `T` вычисляются один раз в `New` по тегам `db` (иначе по имени поля в нижнем регистре; вложенные структуры не поддерживаются), SQL строится через `db/qb`, выполняется через `*db.DB`, а строки маппятся автоматическим маппером `db`.

## Константы

- `const DefaultLimit = 20` — размер страницы по умолчанию при `PageOpts.Limit <= 0`.

## Опции

### `Option`

```go
type Option func(*config)
```

Настраивает `Repo[T]` в `New`.

- `func WithPK(column string) Option` — задаёт колонку первичного ключа (по умолчанию `"id"` или поле с тегом `db:"...,pk"`).
- `func WithColumns(cols ...string) Option` — ограничивает набор колонок репозитория (PK должен входить в набор; имена проверяются как SQL-идентификаторы).

### `QueryOption`

Настраивает `All`.

- `func Where(preds ...qb.Predicate) QueryOption` — добавляет условия `WHERE`.
- `func OrderBy(column string, desc bool) QueryOption` — добавляет `ORDER BY column` (`desc: true` — по убыванию).
- `func Limit(n int) QueryOption` — задаёт `LIMIT`.
- `func Offset(n int) QueryOption` — задаёт `OFFSET` (требует `Limit`).

## `Repo[T]`

`type Repo[T any] struct { ... }` — репозиторий одной таблицы для структуры `T`.

- `func New[T any](d *db.DB, table string, opts ...Option) *Repo[T]` — создаёт репозиторий для `table`. Ошибки конфигурации сохраняются и возвращаются из `Err()` и всех методов.
- `func (r *Repo[T]) Err() error` — возвращает ошибку конфигурации из `New`.
- `func (r *Repo[T]) ByID(ctx context.Context, id any) (T, error)` — возвращает одну запись по первичному ключу (`db.ErrNoRows`, если не найдена).
- `func (r *Repo[T]) All(ctx context.Context, opts ...QueryOption) ([]T, error)` — возвращает записи, удовлетворяющие `opts`.
- `func (r *Repo[T]) Insert(ctx context.Context, v *T) error` — вставляет `*v` (без PK) и заполняет поле PK в `v`, если диалект поддерживает `RETURNING` или `LastInsertId`.
- `func (r *Repo[T]) Update(ctx context.Context, v *T) error` — обновляет запись по PK значением всех остальных колонок `v`.
- `func (r *Repo[T]) Delete(ctx context.Context, id any) (int64, error)` — удаляет запись по первичному ключу `id` и возвращает `RowsAffected`.
- `func (r *Repo[T]) Page(ctx context.Context, opts PageOpts) (Page[T], error)` — возвращает страницу записей `T`.

## Типы пагинации

### `PageOpts`

Параметры для `Repo[T].Page`. Поддерживает keyset-пагинацию (`After != nil` или `Offset <= 0`) и offset-пагинацию (`Offset > 0`).

| Поле | Тип | Описание |
| :--- | :--- | :--- |
| `Limit` | `int` | Размер страницы (`<= 0` использует `DefaultLimit`). |
| `After` | `any` | Курсор keyset-режима (значение колонки `Order`). |
| `Offset` | `int` | Смещение для offset-пагинации (`> 0` включает offset-режим). |
| `Order` | `string` | Колонка сортировки (по умолчанию PK). |
| `Desc` | `bool` | Сортировка по убыванию. |

### `Page[T]`

Результат `Repo[T].Page`.

| Поле | Тип | Описание |
| :--- | :--- | :--- |
| `Items` | `[]T` | Записи текущей страницы. |
| `Next` | `any` | Курсор следующей страницы (PK последней записи в keyset-режиме, `Offset+Limit` в offset-режиме; `nil`, если `HasMore == false`). |
| `HasMore` | `bool` | Есть ли ещё записи после текущей страницы. |
| `Offset` | `int` | Использованное смещение в offset-режиме. |
| `Limit` | `int` | Эффективный лимит страницы. |
