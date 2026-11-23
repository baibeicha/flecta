// Package repo — тонкий типобезопасный репозиторий поверх flecta/db и db/qb.
//
// Это не ORM: репозиторий один раз вычисляет метаданные типа T по тегам `db`
// (колонки и первичный ключ), строит SQL билдером db/qb, выполняет его через
// *db.DB и мапит строки автоматическим маппером flecta.
//
//	type User struct {
//		ID   int64  `db:"id"`
//		Name string `db:"name"`
//	}
//
//	users := repo.New[User](d, "users")
//	u, err := users.ByID(ctx, 1)
//
// Колонка называется по тегу db:"name", без тега — по имени поля в нижнем
// регистре (как в авто-маппере flecta). Вложенные (embedded) структуры не
// поддерживаются. Первичный ключ — колонка из тега db:"id,pk", иначе "id";
// repo.WithPK задаёт его явно, repo.WithColumns ограничивает набор колонок.
//
// Метаданные вычисляются в New. Так как New не возвращает ошибку, ошибка
// конфигурации сохраняется в Repo: её возвращает каждый метод, а также Err.
package repo

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/qb"
)

// DefaultLimit — размер страницы по умолчанию (PageOpts.Limit <= 0).
const DefaultLimit = 20

var (
	errNilRepo            = errors.New("repo: nil repo")
	errNilValue           = errors.New("repo: nil value")
	errNilPrimaryKey      = errors.New("repo: nil primary key")
	errOffsetWithoutLimit = errors.New("repo: Offset requires Limit")
)

// field — колонка, привязанная к полю структуры T.
type field struct {
	column string
	index  int
}

// meta — метаданные T, вычисленные один раз в New.
type meta struct {
	names  []string // колонки для SELECT (в порядке объявления)
	pk     field    // первичный ключ
	insert []field  // колонки INSERT/UPDATE (всё, кроме PK)
}

// Option — настройка репозитория.
type Option func(*config)

type config struct {
	pk      string
	columns []string
}

// WithPK задаёт колонку первичного ключа (по умолчанию — "id" или тег ",pk").
func WithPK(column string) Option {
	return func(c *config) { c.pk = column }
}

// WithColumns ограничивает набор колонок репозитория (по умолчанию — все
// колонки из тегов db). Первичный ключ обязан входить в набор. Имена
// проверяются как SQL-идентификаторы (ErrInvalidIdentifier).
func WithColumns(cols ...string) Option {
	return func(c *config) { c.columns = append(c.columns, cols...) }
}

// Repo — репозиторий одной таблицы для типа T.
type Repo[T any] struct {
	db    *db.DB
	table string
	meta  *meta
	err   error
}

// New создаёт репозиторий таблицы table для типа T.
//
// Метаданные (колонки и PK) вычисляются сразу; ошибка конфигурации
// сохраняется в Repo и возвращается из каждого метода (см. также Err).
func New[T any](d *db.DB, table string, opts ...Option) *Repo[T] {
	var cfg config
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	r := &Repo[T]{db: d, table: table}
	switch {
	case d == nil:
		r.err = errors.New("repo: nil db")
	case strings.TrimSpace(table) == "":
		r.err = errors.New("repo: empty table name")
	default:
		// Имя таблицы попадает в SQL текстом: небезопасное значение должно
		// отсекаться до первого запроса.
		if err := qb.ValidateIdentifier(table); err != nil {
			r.err = fmt.Errorf("repo: table %q: %w", table, err)
			break
		}
		r.meta, r.err = buildMeta[T](cfg)
	}
	return r
}

// Err возвращает ошибку конфигурации, найденную в New.
func (r *Repo[T]) Err() error {
	if r == nil {
		return errNilRepo
	}
	return r.err
}

func (r *Repo[T]) ready() error {
	if r == nil {
		return errNilRepo
	}
	return r.err
}

// buildMeta вычисляет метаданные T: колонки, PK и колонки для INSERT/UPDATE.
func buildMeta[T any](cfg config) (*meta, error) {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("repo: %s must be a struct", t)
	}

	all := make([]field, 0, t.NumField())
	tagPK := ""
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() || f.Anonymous {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("db"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		// Колонка из тега тоже попадает в SQL текстом.
		if err := qb.ValidateIdentifier(name); err != nil {
			return nil, fmt.Errorf("repo: %s: db tag: %w", t, err)
		}
		all = append(all, field{column: name, index: i})
		if hasTagOption(opts, "pk") {
			tagPK = name
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("repo: %s has no exported fields with db columns", t)
	}

	fields := all
	if len(cfg.columns) > 0 {
		byName := make(map[string]field, len(all))
		for _, f := range all {
			byName[f.column] = f
		}
		fields = make([]field, 0, len(cfg.columns))
		seen := make(map[string]bool, len(cfg.columns))
		for _, name := range cfg.columns {
			// WithColumns тоже задаёт SELECT-колонки: проверяем формат до
			// сверки с метаданными T.
			if err := qb.ValidateIdentifier(name); err != nil {
				return nil, fmt.Errorf("repo: %s: WithColumns: %w", t, err)
			}
			f, ok := byName[name]
			if !ok {
				return nil, fmt.Errorf("repo: %s: unknown column %q (WithColumns)", t, name)
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			fields = append(fields, f)
		}
	}

	pkName := cfg.pk
	if pkName == "" {
		pkName = tagPK
	}
	if pkName == "" {
		pkName = "id"
	}
	if err := qb.ValidateIdentifier(pkName); err != nil {
		return nil, fmt.Errorf("repo: %s: primary key: %w", t, err)
	}
	pk, ok := findField(all, pkName)
	if !ok {
		return nil, fmt.Errorf("repo: %s: primary key column %q not found (see WithPK)", t, pkName)
	}
	if !hasField(fields, pkName) {
		return nil, fmt.Errorf("repo: %s: primary key column %q is not included by WithColumns", t, pkName)
	}

	names := make([]string, len(fields))
	insert := make([]field, 0, len(fields))
	for i, f := range fields {
		names[i] = f.column
		if f.column != pk.column {
			insert = append(insert, f)
		}
	}
	return &meta{
		names:  names,
		pk:     pk,
		insert: insert,
	}, nil
}

func hasTagOption(opts, want string) bool {
	for _, o := range strings.Split(opts, ",") {
		if strings.TrimSpace(o) == want {
			return true
		}
	}
	return false
}

func findField(fields []field, column string) (field, bool) {
	for _, f := range fields {
		if f.column == column {
			return f, true
		}
	}
	return field{}, false
}

func hasField(fields []field, column string) bool {
	_, ok := findField(fields, column)
	return ok
}

// ByID возвращает запись по первичному ключу.
// Если записи нет — ошибка db.ErrNoRows (errors.Is).
func (r *Repo[T]) ByID(ctx context.Context, id any) (T, error) {
	var zero T
	if err := r.ready(); err != nil {
		return zero, err
	}

	query, args, err := qb.Select(r.meta.names...).From(r.table).
		Where(qb.Eq(r.meta.pk.column, id)).
		Limit(1).
		Build(r.db.Dialect())
	if err != nil {
		return zero, fmt.Errorf("repo: %s: by id: %w", r.table, err)
	}
	return r.db.QueryOne[T](ctx, query, args...)
}

// All возвращает все записи; opts позволяют добавить условия, сортировку и
// LIMIT/OFFSET. Без явной сортировки порядок строк не гарантируется.
func (r *Repo[T]) All(ctx context.Context, opts ...QueryOption) ([]T, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}

	var o queryOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.offset > 0 && o.limit <= 0 {
		return nil, errOffsetWithoutLimit
	}

	b := qb.Select(r.meta.names...).From(r.table)
	if len(o.where) > 0 {
		b = b.Where(o.where...)
	}
	if o.order != "" {
		// Сортировка часто приходит из ?sort=; небезопасное имя — ошибка,
		// а не SQL-фрагмент.
		if err := qb.ValidateIdentifier(o.order); err != nil {
			return nil, fmt.Errorf("repo: %s: order by: %w", r.table, err)
		}
		b = b.OrderBy(o.order, o.desc)
	}
	if o.limit > 0 {
		b = b.Limit(o.limit)
	}
	if o.offset > 0 {
		b = b.Offset(o.offset)
	}

	query, args, err := b.Build(r.db.Dialect())
	if err != nil {
		return nil, fmt.Errorf("repo: %s: all: %w", r.table, err)
	}
	items, err := r.db.Query[T](ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}

// Insert вставляет v и записывает сгенерированный PK обратно в v.
//
// Значения передаются именованными параметрами: INSERT ... VALUES (:col, ...).
// Имена колонок при этом используются как имена параметров, поэтому должны быть
// валидными SQL-идентификаторами. Если диалект поддерживает RETURNING, PK
// забирается через "RETURNING pk", иначе — через LastInsertId.
func (r *Repo[T]) Insert(ctx context.Context, v *T) error {
	if err := r.ready(); err != nil {
		return err
	}
	if v == nil {
		return errNilValue
	}
	elem := reflect.ValueOf(v).Elem()
	query, named := r.insertQuery(elem)

	dialect := r.db.Dialect()
	if dialect.SupportsReturning() {
		var args []any
		if len(named) > 0 {
			args = append(args, named)
		}
		id, err := r.db.QueryOne[any](ctx, query+" RETURNING "+r.meta.pk.column, args...)
		if err != nil {
			return fmt.Errorf("repo: %s: insert: %w", r.table, err)
		}
		return assignValue(elem.Field(r.meta.pk.index), id)
	}

	res, err := r.db.Exec(ctx, query, named)
	if err != nil {
		return fmt.Errorf("repo: %s: insert: %w", r.table, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("repo: %s: insert: last insert id: %w", r.table, err)
	}
	return assignValue(elem.Field(r.meta.pk.index), id)
}

// insertQuery собирает "INSERT ... VALUES (:col, ...)" и именованные аргументы.
func (r *Repo[T]) insertQuery(elem reflect.Value) (string, db.Named) {
	if len(r.meta.insert) == 0 {
		return "INSERT INTO " + r.table + " DEFAULT VALUES", nil
	}
	cols := make([]string, len(r.meta.insert))
	placeholders := make([]string, len(r.meta.insert))
	named := make(db.Named, len(r.meta.insert))
	for i, f := range r.meta.insert {
		cols[i] = f.column
		placeholders[i] = ":" + f.column
		named[f.column] = elem.Field(f.index).Interface()
	}
	query := "INSERT INTO " + r.table +
		" (" + strings.Join(cols, ", ") + ")" +
		" VALUES (" + strings.Join(placeholders, ", ") + ")"
	return query, named
}

// Update перезаписывает все неключевые колонки записи: WHERE pk = v.pk.
func (r *Repo[T]) Update(ctx context.Context, v *T) error {
	if err := r.ready(); err != nil {
		return err
	}
	if v == nil {
		return errNilValue
	}
	elem := reflect.ValueOf(v).Elem()
	pkVal := elem.Field(r.meta.pk.index)
	if pkVal.IsZero() {
		return fmt.Errorf("repo: %s: update: zero primary key %q", r.table, r.meta.pk.column)
	}

	u := qb.Update(r.table).Where(qb.Eq(r.meta.pk.column, pkVal.Interface()))
	for _, f := range r.meta.insert {
		u = u.Set(f.column, elem.Field(f.index).Interface())
	}

	query, args, err := u.Build(r.db.Dialect())
	if err != nil {
		return fmt.Errorf("repo: %s: update: %w", r.table, err)
	}
	if _, err := r.db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("repo: %s: update: %w", r.table, err)
	}
	return nil
}

// Delete удаляет запись по первичному ключу и возвращает число удалённых строк.
func (r *Repo[T]) Delete(ctx context.Context, id any) (int64, error) {
	if err := r.ready(); err != nil {
		return 0, err
	}
	if id == nil {
		return 0, errNilPrimaryKey
	}

	query, args, err := qb.Delete(r.table).Where(qb.Eq(r.meta.pk.column, id)).Build(r.db.Dialect())
	if err != nil {
		return 0, fmt.Errorf("repo: %s: delete: %w", r.table, err)
	}
	res, err := r.db.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("repo: %s: delete: %w", r.table, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("repo: %s: delete: rows affected: %w", r.table, err)
	}
	return n, nil
}

// ─── QueryOption ──────────────────────────────────────────────────────────

// QueryOption — опция запроса для All.
type QueryOption func(*queryOptions)

type queryOptions struct {
	where  []qb.Predicate
	order  string
	desc   bool
	limit  int
	offset int
}

// Where добавляет условия (объединяются через AND).
func Where(preds ...qb.Predicate) QueryOption {
	return func(o *queryOptions) { o.where = append(o.where, preds...) }
}

// OrderBy задаёт сортировку по колонке. Имя проверяется как SQL-идентификатор
// (ErrInvalidIdentifier): значение можно брать из пользовательского ввода,
// только если оно прошло эту проверку.
func OrderBy(column string, desc bool) QueryOption {
	return func(o *queryOptions) {
		o.order = column
		o.desc = desc
	}
}

// Limit ограничивает число строк (<= 0 — без ограничения).
func Limit(n int) QueryOption {
	return func(o *queryOptions) { o.limit = n }
}

// Offset пропускает строки; требует Limit.
func Offset(n int) QueryOption {
	return func(o *queryOptions) { o.offset = n }
}

// ─── присваивание значений полям ──────────────────────────────────────────

// assignValue записывает src в поле dst: точное совпадение типов, числовые
// конверсии (int64 -> int и т.п.) и []byte -> string.
func assignValue(dst reflect.Value, src any) error {
	if !dst.CanSet() {
		return fmt.Errorf("repo: field %s is not settable", dst.Type())
	}
	if dst.Kind() == reflect.Pointer {
		if src == nil {
			dst.SetZero()
			return nil
		}
		if dst.IsNil() {
			dst.Set(reflect.New(dst.Type().Elem()))
		}
		return assignValue(dst.Elem(), src)
	}
	if src == nil {
		dst.SetZero()
		return nil
	}

	sv := reflect.ValueOf(src)
	if sv.Type().AssignableTo(dst.Type()) {
		dst.Set(sv)
		return nil
	}
	if isNumeric(sv.Kind()) && isNumeric(dst.Kind()) {
		dst.Set(sv.Convert(dst.Type()))
		return nil
	}
	if dst.Kind() == reflect.String && sv.Kind() == reflect.Slice && sv.Type().Elem().Kind() == reflect.Uint8 {
		dst.SetString(string(sv.Bytes()))
		return nil
	}
	return fmt.Errorf("repo: cannot assign %T to %s", src, dst.Type())
}

func isNumeric(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}
