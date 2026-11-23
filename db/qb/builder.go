// Package qb — fluent-билдер SQL поверх github.com/Masterminds/squirrel.
//
// Пакет только строит запросы: Build(dialect) возвращает SQL и аргументы,
// готовые для db.DB.Exec/Query/QueryOne. Плейсхолдеры выбираются по диалекту:
// postgres — $1..$n, все остальные — ?. Поэтому один и тот же билдер работает
// и с PostgreSQL, и с SQLite/MySQL.
//
//	query, args, err := qb.Select("id", "name").From("users").
//		Where(qb.Eq("id", 1)).Limit(1).Build(d.Dialect())
//
// Условия WHERE собираются предикатами (см. where.go) и объединяются через AND.
// UPDATE и DELETE без WHERE считаются ошибкой, чтобы не переписать таблицу
// целиком; RETURNING проверяется на поддержку диалектом.
//
// # Проверка идентификаторов
//
// Колонки и таблицы подставляются в SQL текстом, поэтому все они проверяются
// при сборке: допустим простой идентификатор с необязательным квалификатором
// ("id", "users.id"); в From дополнительно допустим алиас ("users u", "users AS u").
// Небезопасное значение (например, "id; DROP TABLE users") даёт
// ErrInvalidIdentifier. Join принимает готовую клаузу целиком и не проверяется:
// его аргумент должен быть константой, а не пользовательским вводом.
//
// Типы билдеров названы SelectBuilder/InsertBuilder/UpdateBuilder/DeleteBuilder:
// в Go тип и функция не могут называться одинаково, поэтому конструкторы
// Select/Insert/Update/Delete возвращают соответствующие *…Builder.
package qb

import (
	"errors"
	"fmt"
	"strings"

	squirrel "github.com/Masterminds/squirrel"

	"github.com/baibeicha/flecta/db"
)

var (
	// ErrNilDialect — Build вызван без диалекта.
	ErrNilDialect = errors.New("qb: nil dialect")
	// ErrEmptyWhere — UPDATE/DELETE без WHERE (защита от массовых изменений).
	ErrEmptyWhere = errors.New("qb: update/delete without WHERE")
	// ErrReturningUnsupported — RETURNING не поддерживается диалектом.
	ErrReturningUnsupported = errors.New("qb: RETURNING is not supported by dialect")
)

// placeholderFormat выбирает формат плейсхолдеров по диалекту:
// postgres — squirrel.Dollar ($1, $2, ...), остальные — squirrel.Question (?).
func placeholderFormat(d db.Dialect) squirrel.PlaceholderFormat {
	if d.Name() == "postgres" {
		return squirrel.Dollar
	}
	return squirrel.Question
}

// ─── SELECT ───────────────────────────────────────────────────────────────

// SelectBuilder — билдер SELECT.
type SelectBuilder struct {
	columns []string
	from    string
	where   []Predicate
	joins   []string
	orderBy []ordering
	limit   *int
	offset  *int
}

type ordering struct {
	column string
	desc   bool
}

// Select начинает SELECT с перечисленными колонками.
// Колонки проверяются при Build (ErrInvalidIdentifier).
func Select(cols ...string) *SelectBuilder {
	return &SelectBuilder{columns: cols}
}

// From задаёт таблицу; алиас пишется прямо в строке: "users u".
// Имя таблицы и алиас проверяются при Build (ErrInvalidIdentifier).
func (s *SelectBuilder) From(table string) *SelectBuilder {
	s.from = table
	return s
}

// Where добавляет условия; несколько условий объединяются через AND.
func (s *SelectBuilder) Where(pred ...Predicate) *SelectBuilder {
	s.where = append(s.where, pred...)
	return s
}

// Join добавляет JOIN-клаузу целиком, вместе с префиксом:
// "JOIN orders o ON o.user_id = u.id".
//
// Клауза не проверяется (это произвольный SQL): аргумент должен быть
// константой, а не пользовательским вводом.
func (s *SelectBuilder) Join(clause string) *SelectBuilder {
	s.joins = append(s.joins, clause)
	return s
}

// OrderBy добавляет сортировку по колонке (desc — по убыванию).
// Колонка проверяется при Build (ErrInvalidIdentifier).
func (s *SelectBuilder) OrderBy(col string, desc bool) *SelectBuilder {
	s.orderBy = append(s.orderBy, ordering{column: col, desc: desc})
	return s
}

// Limit ограничивает число строк.
func (s *SelectBuilder) Limit(n int) *SelectBuilder {
	s.limit = &n
	return s
}

// Offset пропускает n строк.
func (s *SelectBuilder) Offset(n int) *SelectBuilder {
	s.offset = &n
	return s
}

// Build собирает SQL и аргументы под указанный диалект.
func (s *SelectBuilder) Build(d db.Dialect) (string, []any, error) {
	if s == nil {
		return "", nil, errors.New("qb: nil select")
	}
	if d == nil {
		return "", nil, ErrNilDialect
	}
	if len(s.columns) == 0 {
		return "", nil, errors.New("qb: select without columns")
	}
	if s.from == "" {
		return "", nil, errors.New("qb: select without table")
	}
	if s.limit != nil && *s.limit < 0 {
		return "", nil, fmt.Errorf("qb: negative limit %d", *s.limit)
	}
	if s.offset != nil && *s.offset < 0 {
		return "", nil, fmt.Errorf("qb: negative offset %d", *s.offset)
	}
	if err := validateColumns(s.columns); err != nil {
		return "", nil, err
	}
	if err := validateTable(s.from); err != nil {
		return "", nil, err
	}
	for _, o := range s.orderBy {
		if err := ValidateIdentifier(o.column); err != nil {
			return "", nil, err
		}
	}
	if err := validatePredicates(s.where); err != nil {
		return "", nil, err
	}

	b := squirrel.Select(s.columns...).PlaceholderFormat(placeholderFormat(d)).From(s.from)
	for _, j := range s.joins {
		if strings.TrimSpace(j) != "" {
			b = b.JoinClause(j)
		}
	}
	for _, p := range s.where {
		if p != nil {
			b = b.Where(p.toSquirrel())
		}
	}
	for _, o := range s.orderBy {
		if o.desc {
			b = b.OrderBy(o.column + " DESC")
		} else {
			b = b.OrderBy(o.column + " ASC")
		}
	}
	if s.limit != nil {
		b = b.Limit(uint64(*s.limit))
	}
	if s.offset != nil {
		b = b.Offset(uint64(*s.offset))
	}

	query, args, err := b.ToSql()
	if err != nil {
		return "", nil, err
	}
	return query, args, nil
}

// ─── INSERT ───────────────────────────────────────────────────────────────

// InsertBuilder — билдер INSERT.
type InsertBuilder struct {
	table     string
	columns   []string
	values    [][]any
	returning []string
}

// Insert начинает INSERT в таблицу.
func Insert(table string) *InsertBuilder {
	return &InsertBuilder{table: table}
}

// Columns задаёт список колонок вставляемой строки.
// Колонки проверяются при Build (ErrInvalidIdentifier).
func (i *InsertBuilder) Columns(cols ...string) *InsertBuilder {
	i.columns = append(i.columns, cols...)
	return i
}

// Values добавляет строку значений; повторный вызов добавляет ещё строку.
func (i *InsertBuilder) Values(vals ...any) *InsertBuilder {
	i.values = append(i.values, vals)
	return i
}

// Returning добавляет RETURNING cols; Build вернёт ошибку, если диалект
// не поддерживает RETURNING (например, MySQL). Колонки проверяются как
// идентификаторы (ErrInvalidIdentifier).
func (i *InsertBuilder) Returning(cols ...string) *InsertBuilder {
	i.returning = append(i.returning, cols...)
	return i
}

// Build собирает SQL и аргументы под указанный диалект.
func (i *InsertBuilder) Build(d db.Dialect) (string, []any, error) {
	if i == nil {
		return "", nil, errors.New("qb: nil insert")
	}
	if d == nil {
		return "", nil, ErrNilDialect
	}
	if i.table == "" {
		return "", nil, errors.New("qb: insert without table")
	}
	if err := validateTableStrict(i.table); err != nil {
		return "", nil, err
	}
	if err := validateColumns(i.columns); err != nil {
		return "", nil, err
	}
	if err := validateColumns(i.returning); err != nil {
		return "", nil, err
	}
	if len(i.values) == 0 {
		return "", nil, fmt.Errorf("qb: insert into %q without values", i.table)
	}
	if len(i.returning) > 0 && !d.SupportsReturning() {
		return "", nil, fmt.Errorf("%w: %s", ErrReturningUnsupported, d.Name())
	}

	b := squirrel.Insert(i.table).PlaceholderFormat(placeholderFormat(d))
	if len(i.columns) > 0 {
		b = b.Columns(i.columns...)
	}
	for _, row := range i.values {
		b = b.Values(row...)
	}
	if len(i.returning) > 0 {
		b = b.Suffix("RETURNING " + strings.Join(i.returning, ", "))
	}

	query, args, err := b.ToSql()
	if err != nil {
		return "", nil, err
	}
	return query, args, nil
}

// ─── UPDATE ───────────────────────────────────────────────────────────────

// UpdateBuilder — билдер UPDATE.
type UpdateBuilder struct {
	table string
	sets  []assignment
	where []Predicate
}

type assignment struct {
	column string
	value  any
}

// Update начинает UPDATE таблицы.
func Update(table string) *UpdateBuilder {
	return &UpdateBuilder{table: table}
}

// Set добавляет присваивание "column = value".
// Колонка проверяется при Build (ErrInvalidIdentifier).
func (u *UpdateBuilder) Set(col string, val any) *UpdateBuilder {
	u.sets = append(u.sets, assignment{column: col, value: val})
	return u
}

// Where добавляет условия; несколько условий объединяются через AND.
func (u *UpdateBuilder) Where(pred ...Predicate) *UpdateBuilder {
	u.where = append(u.where, pred...)
	return u
}

// Build собирает SQL и аргументы под указанный диалект.
// UPDATE без WHERE — ошибка (ErrEmptyWhere).
func (u *UpdateBuilder) Build(d db.Dialect) (string, []any, error) {
	if u == nil {
		return "", nil, errors.New("qb: nil update")
	}
	if d == nil {
		return "", nil, ErrNilDialect
	}
	if u.table == "" {
		return "", nil, errors.New("qb: update without table")
	}
	if err := validateTableStrict(u.table); err != nil {
		return "", nil, err
	}
	if len(u.where) == 0 {
		return "", nil, fmt.Errorf("%w: update %q", ErrEmptyWhere, u.table)
	}
	if len(u.sets) == 0 {
		return "", nil, fmt.Errorf("qb: update %q without SET", u.table)
	}
	for _, s := range u.sets {
		if err := ValidateIdentifier(s.column); err != nil {
			return "", nil, err
		}
	}
	if err := validatePredicates(u.where); err != nil {
		return "", nil, err
	}

	b := squirrel.Update(u.table).PlaceholderFormat(placeholderFormat(d))
	for _, s := range u.sets {
		b = b.Set(s.column, s.value)
	}
	for _, p := range u.where {
		if p != nil {
			b = b.Where(p.toSquirrel())
		}
	}

	query, args, err := b.ToSql()
	if err != nil {
		return "", nil, err
	}
	return query, args, nil
}

// ─── DELETE ───────────────────────────────────────────────────────────────

// DeleteBuilder — билдер DELETE.
type DeleteBuilder struct {
	table string
	where []Predicate
}

// Delete начинает DELETE из таблицы.
func Delete(table string) *DeleteBuilder {
	return &DeleteBuilder{table: table}
}

// Where добавляет условия; несколько условий объединяются через AND.
func (d *DeleteBuilder) Where(pred ...Predicate) *DeleteBuilder {
	d.where = append(d.where, pred...)
	return d
}

// Build собирает SQL и аргументы под указанный диалект.
// DELETE без WHERE — ошибка (ErrEmptyWhere).
func (d *DeleteBuilder) Build(dialect db.Dialect) (string, []any, error) {
	if d == nil {
		return "", nil, errors.New("qb: nil delete")
	}
	if dialect == nil {
		return "", nil, ErrNilDialect
	}
	if d.table == "" {
		return "", nil, errors.New("qb: delete without table")
	}
	if err := validateTableStrict(d.table); err != nil {
		return "", nil, err
	}
	if len(d.where) == 0 {
		return "", nil, fmt.Errorf("%w: delete %q", ErrEmptyWhere, d.table)
	}
	if err := validatePredicates(d.where); err != nil {
		return "", nil, err
	}

	b := squirrel.Delete(d.table).PlaceholderFormat(placeholderFormat(dialect))
	for _, p := range d.where {
		if p != nil {
			b = b.Where(p.toSquirrel())
		}
	}

	query, args, err := b.ToSql()
	if err != nil {
		return "", nil, err
	}
	return query, args, nil
}
