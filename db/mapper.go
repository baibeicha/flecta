package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// Row — строка результата (реализуется *sql.Rows).
type Row interface {
	Columns() ([]string, error)
	Scan(dest ...any) error
}

// RowMapper превращает строку в T.
type RowMapper[T any] interface {
	Map(ctx context.Context, row Row) (T, error)
}

// MapperFunc — адаптер функции к RowMapper.
type MapperFunc[T any] func(ctx context.Context, row Row) (T, error)

// Map реализует RowMapper.
func (f MapperFunc[T]) Map(ctx context.Context, row Row) (T, error) {
	return f(ctx, row)
}

// mapperRegistry — пользовательские мапперы по типу T.
var mapperRegistry sync.Map // reflect.Type -> RowMapper[T]

// RegisterMapper регистрирует маппер для T: Query[T] начнёт использовать его
// вместо автоматического. Вызывать до старта приложения.
func RegisterMapper[T any](m RowMapper[T]) {
	if m == nil {
		return
	}
	mapperRegistry.Store(reflect.TypeFor[T](), m)
}

// MapperRegistered сообщает, зарегистрирован ли маппер для T.
func MapperRegistered[T any]() bool {
	_, ok := mapperRegistry.Load(reflect.TypeFor[T]())
	return ok
}

func mapperFor[T any](strict bool) RowMapper[T] {
	if m, ok := mapperRegistry.Load(reflect.TypeFor[T]()); ok {
		if typed, ok := m.(RowMapper[T]); ok {
			return typed
		}
	}
	return newAutoMapper[T](strict)
}

// ─── автоматический маппер ────────────────────────────────────────────────

type fieldPath []int

type plan struct {
	flat  bool // скаляр/не-структура
	byCol map[string]fieldPath
}

var planCache sync.Map // reflect.Type -> *plan

func planFor(t reflect.Type) *plan {
	if cached, ok := planCache.Load(t); ok {
		return cached.(*plan)
	}
	p := &plan{byCol: map[string]fieldPath{}}
	if t.Kind() != reflect.Struct {
		p.flat = true
	} else {
		buildPlan(t, nil, p, 0)
	}
	actual, _ := planCache.LoadOrStore(t, p)
	return actual.(*plan)
}

func buildPlan(t reflect.Type, prefix fieldPath, p *plan, depth int) {
	if depth > 8 {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("db")
		name, _, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}

		path := append(append(fieldPath{}, prefix...), i)

		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Ptr {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				// вложенные embedded-указатели не сканируем: избегаем nil-паники
				if f.Type.Kind() == reflect.Struct {
					buildPlan(ft, path, p, depth+1)
				}
				continue
			}
		}

		col := name
		if col == "" {
			col = strings.ToLower(f.Name)
		}
		p.byCol[col] = path
	}
}

type autoMapper[T any] struct {
	typ    reflect.Type
	plan   *plan
	strict bool
}

func newAutoMapper[T any](strict bool) RowMapper[T] {
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return &autoMapper[T]{typ: t, plan: planFor(t), strict: strict}
}

// Map реализует RowMapper.
func (m *autoMapper[T]) Map(_ context.Context, row Row) (T, error) {
	var zero T

	if m.plan.flat {
		var v T
		if err := row.Scan(&v); err != nil {
			return zero, err
		}
		return v, nil
	}

	cols, err := row.Columns()
	if err != nil {
		return zero, err
	}

	v := reflect.New(m.typ).Elem()
	dest := make([]any, len(cols))
	for i, col := range cols {
		path, ok := m.plan.byCol[col]
		if !ok {
			if m.strict {
				return zero, fmt.Errorf("db: unknown column %q for %s", col, m.typ)
			}
			var discard any
			dest[i] = &discard
			continue
		}
		dest[i] = v.FieldByIndex(path).Addr().Interface()
	}

	if err := row.Scan(dest...); err != nil {
		return zero, err
	}

	if len(dest) == 0 {
		return zero, errors.New("db: row has no columns")
	}

	if out, ok := v.Interface().(T); ok {
		return out, nil
	}
	// T — указатель на структуру
	ptr := reflect.New(m.typ)
	ptr.Elem().Set(v)
	if out, ok := ptr.Interface().(T); ok {
		return out, nil
	}
	return zero, fmt.Errorf("db: cannot map %s", reflect.TypeFor[T]())
}
