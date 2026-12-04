# Package `qb`

`import "github.com/baibeicha/flecta/db/qb"`

Package `qb` is a fluent SQL query builder on top of `github.com/Masterminds/squirrel`. `Build(dialect)` returns SQL and arguments ready for `db.DB.Exec`, `Query`, or `QueryOne`, formatting placeholders according to the dialect (`$1..$n` for `postgres`, `?` for all others).

Column and table identifiers are validated at build time against strict identifier patterns (`ErrInvalidIdentifier`). `UPDATE` and `DELETE` without `WHERE` return `ErrEmptyWhere`.

## Errors

- `var ErrNilDialect = errors.New("qb: nil dialect")` — `Build` called with a `nil` `db.Dialect`.
- `var ErrEmptyWhere = errors.New("qb: update/delete without WHERE")` — `UpdateBuilder.Build` or `DeleteBuilder.Build` called without `Where`.
- `var ErrReturningUnsupported = errors.New("qb: RETURNING is not supported by dialect")` — `InsertBuilder.Returning` used with a dialect where `SupportsReturning()` is `false`.
- `var ErrInvalidIdentifier = errors.New("qb: invalid SQL identifier")` — unsafe column or table identifier.

## Identifier Validation

- `func ValidIdentifier(s string) bool` — reports whether `s` is a safe SQL identifier (`"id"`, `"users.id"`, `"public.users"`).
- `func ValidateIdentifier(s string) error` — returns `ErrInvalidIdentifier` if `s` is not a valid identifier.

## Predicates

### `Predicate`

Closed interface representing a `WHERE` condition. Created only by predicate functions below.

- `func Eq(col string, v any) Predicate` — `col = v` (or `col IS NULL` for `nil`).
- `func Ne(col string, v any) Predicate` — `col <> v` (or `col IS NOT NULL` for `nil`).
- `func Gt(col string, v any) Predicate` — `col > v`.
- `func Gte(col string, v any) Predicate` — `col >= v`.
- `func Lt(col string, v any) Predicate` — `col < v`.
- `func Lte(col string, v any) Predicate` — `col <= v`.
- `func Like(col, pattern string) Predicate` — `col LIKE pattern`.
- `func In(col string, vals ...any) Predicate` — `col IN (v1, v2, ...)`.
- `func NotIn(col string, vals ...any) Predicate` — `col NOT IN (v1, v2, ...)`.
- `func IsNull(col string) Predicate` — `col IS NULL`.
- `func NotNull(col string) Predicate` — `col IS NOT NULL`.
- `func And(preds ...Predicate) Predicate` — combines predicates with `AND` (empty list yields `(1=1)`).
- `func Or(preds ...Predicate) Predicate` — combines predicates with `OR` (empty list yields `(1=0)`).
- `func Not(p Predicate) Predicate` — negates `p` (`NOT (pred)`; `nil` yields `(1=1)`).

## Builders

### `SelectBuilder`

- `func Select(cols ...string) *SelectBuilder` — starts a `SELECT` with `cols`.
- `func (s *SelectBuilder) From(table string) *SelectBuilder` — sets the table (supports optional alias, e.g. `"users u"` or `"users AS u"`).
- `func (s *SelectBuilder) Where(pred ...Predicate) *SelectBuilder` — appends `WHERE` predicates (joined by `AND`).
- `func (s *SelectBuilder) Join(clause string) *SelectBuilder` — appends a raw `JOIN` clause (not validated; must be a constant, not user input).
- `func (s *SelectBuilder) OrderBy(col string, desc bool) *SelectBuilder` — appends an `ORDER BY` column.
- `func (s *SelectBuilder) Limit(n int) *SelectBuilder` — sets `LIMIT`.
- `func (s *SelectBuilder) Offset(n int) *SelectBuilder` — sets `OFFSET`.
- `func (s *SelectBuilder) Build(d db.Dialect) (string, []any, error)` — builds SQL and arguments.

### `InsertBuilder`

- `func Insert(table string) *InsertBuilder` — starts an `INSERT` into `table`.
- `func (i *InsertBuilder) Columns(cols ...string) *InsertBuilder` — appends column names.
- `func (i *InsertBuilder) Values(vals ...any) *InsertBuilder` — appends a row of values.
- `func (i *InsertBuilder) Returning(cols ...string) *InsertBuilder` — appends `RETURNING cols`.
- `func (i *InsertBuilder) Build(d db.Dialect) (string, []any, error)` — builds SQL and arguments.

### `UpdateBuilder`

- `func Update(table string) *UpdateBuilder` — starts an `UPDATE` on `table`.
- `func (u *UpdateBuilder) Set(col string, val any) *UpdateBuilder` — adds a `col = val` assignment.
- `func (u *UpdateBuilder) Where(pred ...Predicate) *UpdateBuilder` — appends `WHERE` predicates (required).
- `func (u *UpdateBuilder) Build(d db.Dialect) (string, []any, error)` — builds SQL and arguments.

### `DeleteBuilder`

- `func Delete(table string) *DeleteBuilder` — starts a `DELETE` from `table`.
- `func (d *DeleteBuilder) Where(pred ...Predicate) *DeleteBuilder` — appends `WHERE` predicates (required).
- `func (d *DeleteBuilder) Build(dialect db.Dialect) (string, []any, error)` — builds SQL and arguments.
