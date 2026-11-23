package repo

import (
	"context"
	"fmt"
	"reflect"

	"github.com/baibeicha/flecta/db/qb"
)

// Page — страница результатов.
//
// Next — курсор следующей страницы: в keyset-режиме (включая первую страницу)
// это PK последней записи, в offset-режиме (Offset > 0) — Offset+Limit.
// Next == nil, когда HasMore == false.
type Page[T any] struct {
	Items   []T
	Next    any
	HasMore bool
	Offset  int
	Limit   int
}

// PageOpts — параметры страницы.
//
// Keyset-режим (по курсору) включается, когда After != nil:
//
//	WHERE <Order> > After ORDER BY <Order> LIMIT Limit+1
//
// Первая keyset-страница запрашивается с After == nil: WHERE нет, но Next
// всё равно содержит PK последней записи, поэтому клиент может продолжить
// пагинацию. Offset-режим включается при Offset > 0:
//
//	LIMIT Limit+1 OFFSET Offset
//
// и возвращает Next = Offset+Limit. В обоих режимах читается Limit+1 строка,
// чтобы определить HasMore.
type PageOpts struct {
	// Limit — размер страницы; <= 0 — DefaultLimit.
	Limit int
	// After — курсор keyset-режима (значение колонки Order).
	After any
	// Offset — смещение offset-режима; > 0 включает offset-режим.
	Offset int
	// Order — колонка сортировки; по умолчанию PK.
	Order string
	// Desc — сортировка по убыванию.
	Desc bool
}

// Page возвращает одну страницу записей.
//
// Keyset-пагинация сравнивает After с колонкой Order (по умолчанию — PK),
// поэтому Order должен быть уникальной монотонной колонкой. Курсор Next — это
// PK последней записи: keyset-пагинация рассчитана на Order == PK. Если Order
// задан другой колонкой, используйте offset-режим.
func (r *Repo[T]) Page(ctx context.Context, opts PageOpts) (Page[T], error) {
	if err := r.ready(); err != nil {
		return Page[T]{}, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	order := opts.Order
	if order == "" {
		order = r.meta.pk.column
	}
	// Order приходит из конфигурации/запроса и подставляется в ORDER BY:
	// проверяем его так же, как repo.OrderBy.
	if err := qb.ValidateIdentifier(order); err != nil {
		return Page[T]{}, fmt.Errorf("repo: %s: page: order by: %w", r.table, err)
	}
	// After != nil — keyset с WHERE; After == nil и Offset == 0 — первая
	// страница keyset-пагинации; Offset > 0 — offset-режим.
	keyset := opts.After != nil || opts.Offset <= 0

	page := Page[T]{Limit: limit}
	q := qb.Select(r.meta.names...).From(r.table)
	if keyset {
		if opts.After != nil {
			if opts.Desc {
				q = q.Where(qb.Lt(order, opts.After))
			} else {
				q = q.Where(qb.Gt(order, opts.After))
			}
		}
	} else {
		page.Offset = opts.Offset
		q = q.Offset(opts.Offset)
	}
	q = q.OrderBy(order, opts.Desc).Limit(limit + 1)

	query, args, err := q.Build(r.db.Dialect())
	if err != nil {
		return Page[T]{}, fmt.Errorf("repo: %s: page: %w", r.table, err)
	}
	items, err := r.db.Query[T](ctx, query, args...)
	if err != nil {
		return Page[T]{}, err
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if items == nil {
		items = []T{}
	}
	page.Items = items
	page.HasMore = hasMore

	if hasMore && len(items) > 0 {
		if keyset {
			page.Next = r.pkValue(items[len(items)-1])
		} else {
			page.Next = opts.Offset + limit
		}
	}
	return page, nil
}

// pkValue возвращает значение PK записи (для курсора keyset-пагинации).
func (r *Repo[T]) pkValue(v T) any {
	return reflect.ValueOf(v).Field(r.meta.pk.index).Interface()
}
