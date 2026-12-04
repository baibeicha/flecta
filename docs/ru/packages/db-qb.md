# Пакет `qb`

`import "github.com/baibeicha/flecta/db/qb"`

Пакет `qb` — fluent-билдер SQL-запросов поверх `github.com/Masterminds/squirrel`. `Build(dialect)` возвращает SQL и аргументы для `db.DB.Exec`, `Query` или `QueryOne`, выбирая плейсхолдеры по диалекту (`$1..$n` для `postgres`, `?` для остальных).

Имена колонок и таблиц проверяются при сборке (`ErrInvalidIdentifier`). `UPDATE` и `DELETE` без `WHERE` возвращают `ErrEmptyWhere`.

## Ошибки

- `var ErrNilDialect = errors.New("qb: nil dialect")` — `Build` вызван с `nil` `db.Dialect`.
- `var ErrEmptyWhere = errors.New("qb: update/delete without WHERE")` — `UpdateBuilder.Build` или `DeleteBuilder.Build` вызваны без `Where`.
- `var ErrReturningUnsupported = errors.New("qb: RETURNING is not supported by dialect")` — `InsertBuilder.Returning` использован с диалектом, где `SupportsReturning() == false`.
- `var ErrInvalidIdentifier = errors.New("qb: invalid SQL identifier")` — небезопасный идентификатор колонки или таблицы.

## Проверка идентификаторов

- `func ValidIdentifier(s string) bool` — сообщает, является ли `s` безопасным SQL-идентификатором (`"id"`, `"users.id"`, `"public.users"`).
- `func ValidateIdentifier(s string) error` — возвращает `ErrInvalidIdentifier`, если `s` не является допустимым идентификатором.

## Предикаты

### `Predicate`

Закрытый интерфейс условия `WHERE`. Создаётся только функциями ниже.

- `func Eq(col string, v any) Predicate` — `col = v` (или `col IS NULL` для `nil`).
- `func Ne(col string, v any) Predicate` — `col <> v` (или `col IS NOT NULL` для `nil`).
- `func Gt(col string, v any) Predicate` — `col > v`.
- `func Gte(col string, v any) Predicate` — `col >= v`.
- `func Lt(col string, v any) Predicate` — `col < v`.
- `func Lte(col string, v any) Predicate` — `col <= v`.
- `func Like(col, pattern string) Predicate` — `col LIKE pattern`.
- `func In(col string, vals ...any) Predicate` — `col IN (v1, v2, ...)`.
- `func NotIn(col string, vals ...any) Predicate` — `col NOT IN (v1, v2, ...)`.
- `func IsNull(col string) Predicate` — `col IS NULL`.
- `func NotNull(col string) Predicate` — `col IS NOT NULL`.
- `func And(preds ...Predicate) Predicate` — объединяет условия через `AND` (пустой список даёт `(1=1)`).
- `func Or(preds ...Predicate) Predicate` — объединяет условия через `OR` (пустой список даёт `(1=0)`).
- `func Not(p Predicate) Predicate` — отрицает `p` (`NOT (pred)`; `nil` даёт `(1=1)`).

## Билдеры

### `SelectBuilder`

- `func Select(cols ...string) *SelectBuilder` — начинает `SELECT` с указанными колонками.
- `func (s *SelectBuilder) From(table string) *SelectBuilder` — задаёт таблицу (допускает алиас, например `"users u"` или `"users AS u"`).
- `func (s *SelectBuilder) Where(pred ...Predicate) *SelectBuilder` — добавляет условия `WHERE` (объединяются через `AND`).
- `func (s *SelectBuilder) Join(clause string) *SelectBuilder` — добавляет произвольную `JOIN`-клаузу (не проверяется; должна быть константой, не пользовательским вводом).
- `func (s *SelectBuilder) OrderBy(col string, desc bool) *SelectBuilder` — добавляет сортировку по колонке.
- `func (s *SelectBuilder) Limit(n int) *SelectBuilder` — задаёт `LIMIT`.
- `func (s *SelectBuilder) Offset(n int) *SelectBuilder` — задаёт `OFFSET`.
- `func (s *SelectBuilder) Build(d db.Dialect) (string, []any, error)` — собирает SQL и аргументы.

### `InsertBuilder`

- `func Insert(table string) *InsertBuilder` — начинает `INSERT` в таблицу `table`.
- `func (i *InsertBuilder) Columns(cols ...string) *InsertBuilder` — добавляет список колонок.
- `func (i *InsertBuilder) Values(vals ...any) *InsertBuilder` — добавляет строку значений.
- `func (i *InsertBuilder) Returning(cols ...string) *InsertBuilder` — добавляет `RETURNING cols`.
- `func (i *InsertBuilder) Build(d db.Dialect) (string, []any, error)` — собирает SQL и аргументы.

### `UpdateBuilder`

- `func Update(table string) *UpdateBuilder` — начинает `UPDATE` таблицы `table`.
- `func (u *UpdateBuilder) Set(col string, val any) *UpdateBuilder` — добавляет присваивание `col = val`.
- `func (u *UpdateBuilder) Where(pred ...Predicate) *UpdateBuilder` — добавляет условия `WHERE` (обязательны).
- `func (u *UpdateBuilder) Build(d db.Dialect) (string, []any, error)` — собирает SQL и аргументы.

### `DeleteBuilder`

- `func Delete(table string) *DeleteBuilder` — начинает `DELETE` из таблицы `table`.
- `func (d *DeleteBuilder) Where(pred ...Predicate) *DeleteBuilder` — добавляет условия `WHERE` (обязательны).
- `func (d *DeleteBuilder) Build(dialect db.Dialect) (string, []any, error)` — собирает SQL и аргументы.
