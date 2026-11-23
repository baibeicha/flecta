package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"time"
)

const (
	maxSavepointDepth = 32
	// savepointCleanupTimeout ограничивает откат/освобождение savepoint'а,
	// когда контекст вызывающего уже отменён (например, при панике).
	savepointCleanupTimeout = 5 * time.Second
)

// Tx — транзакция с поддержкой вложенных savepoint'ов.
type Tx struct {
	db    *DB
	tx    *sql.Tx
	depth int
}

// Tx выполняет fn в транзакции: ошибка откатывает, nil коммитит. Если fn
// паникует, транзакция откатывается в defer, а паника пробрасывается дальше —
// соединение возвращается в пул.
func (d *DB) Tx(ctx context.Context, fn func(*Tx) error) error {
	raw, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin: %w", err)
	}
	t := &Tx{db: d, tx: raw}

	finished := false
	defer func() {
		if finished {
			return
		}
		// Паника или ошибка коммита: гарантированно освобождаем соединение.
		_ = raw.Rollback()
	}()

	if err := fn(t); err != nil {
		rbErr := raw.Rollback()
		finished = true
		if rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			return errors.Join(err, rbErr)
		}
		return err
	}
	if err := raw.Commit(); err != nil {
		return fmt.Errorf("db: commit: %w", err)
	}
	finished = true
	return nil
}

// Depth — уровень вложенности (0 — корневая транзакция).
func (t *Tx) Depth() int { return t.depth }

// Nested выполняет fn внутри SAVEPOINT: ошибка откатывает только этот блок.
// Откат и освобождение savepoint'а выполняются в defer, поэтому паника в fn
// не оставляет открытый savepoint: родительская транзакция после recover
// остаётся работоспособной.
func (t *Tx) Nested(ctx context.Context, fn func(*Tx) error) (err error) {
	if t.depth >= maxSavepointDepth {
		return fmt.Errorf("db: savepoint depth exceeded (%d)", maxSavepointDepth)
	}
	name := fmt.Sprintf("flecta_sp_%d", t.depth)
	if _, err := t.tx.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return fmt.Errorf("db: savepoint %s: %w", name, err)
	}

	child := &Tx{db: t.db, tx: t.tx, depth: t.depth + 1}
	released := false
	defer func() {
		if released {
			return
		}
		cleanupCtx, cancel := savepointCleanupContext(ctx)
		defer cancel()

		_, rbErr := t.tx.ExecContext(cleanupCtx, "ROLLBACK TO SAVEPOINT "+name)
		_, relErr := t.tx.ExecContext(cleanupCtx, "RELEASE SAVEPOINT "+name)
		// При панике именованный результат ещё nil и вернуть ошибку нельзя:
		// паника должна дойти до вызывающего, попытка очистки — best effort.
		if err == nil {
			return
		}
		err = errors.Join(err, rbErr, relErr)
	}()

	if err = fn(child); err != nil {
		return err
	}
	if _, err = t.tx.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		return fmt.Errorf("db: release savepoint %s: %w", name, err)
	}
	released = true
	return nil
}

// savepointCleanupContext освобождает cleanup от отмены родительского
// контекста: откат savepoint'а должен пройти даже при отменённом ctx.
func savepointCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), savepointCleanupTimeout)
}

// Exec выполняет запрос в транзакции.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	q, a, err := t.db.prepare(query, args)
	if err != nil {
		return nil, err
	}
	return t.execRaw(ctx, q, a)
}

// execRaw выполняет уже собранный запрос без переписывания Named-параметров,
// применяет query timeout и уведомляет Observer (нормализованным SQL).
func (t *Tx) execRaw(ctx context.Context, query string, args []any) (sql.Result, error) {
	ctx, cancel := t.db.applyQueryTimeout(ctx)
	defer cancel()
	start := time.Now()
	res, err := t.tx.ExecContext(ctx, query, args...)
	t.db.record(ctx, "exec", query, time.Since(start), err)
	return res, err
}

// QueryUsing выполняет запрос в транзакции с явным маппером.
func (t *Tx) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error) {
	if mapper == nil {
		return nil, errors.New("db: nil row mapper")
	}
	q, a, err := t.db.prepare(query, args)
	if err != nil {
		return nil, err
	}

	ctx, cancel := t.db.applyQueryTimeout(ctx)
	defer cancel()

	rows, err := t.tx.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []T
	for rows.Next() {
		v, err := mapper.Map(ctx, rows)
		if err != nil {
			return nil, fmt.Errorf("db: map row: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// QueryIterUsing лениво выполняет запрос в транзакции с явным маппером.
// Rows закрываются при завершении, ошибке или раннем break.
func (t *Tx) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		if mapper == nil {
			yield(zero, errors.New("db: nil row mapper"))
			return
		}
		q, a, err := t.db.prepare(query, args)
		if err != nil {
			yield(zero, err)
			return
		}

		ctx, cancel := t.db.applyQueryTimeout(ctx)
		defer cancel()

		rows, err := t.tx.QueryContext(ctx, q, a...)
		if err != nil {
			yield(zero, err)
			return
		}
		defer rows.Close()

		for rows.Next() {
			v, err := mapper.Map(ctx, rows)
			if err != nil {
				yield(zero, fmt.Errorf("db: map row: %w", err))
				return
			}
			if !yield(v, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(zero, err)
		}
	}
}

// QueryIter лениво выполняет запрос в транзакции.
func (t *Tx) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error] {
	return t.QueryIterUsing(ctx, mapperFor[T](t.db.strict), query, args...)
}

// Query выполняет запрос в транзакции.
func (t *Tx) Query[T any](ctx context.Context, query string, args ...any) ([]T, error) {
	return t.QueryUsing(ctx, mapperFor[T](t.db.strict), query, args...)
}

// QueryOne возвращает первую строку или db.ErrNoRows.
func (t *Tx) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error) {
	var zero T
	items, err := t.Query[T](ctx, query, args...)
	if err != nil {
		return zero, err
	}
	if len(items) == 0 {
		return zero, ErrNoRows
	}
	return items[0], nil
}

// QueryUsingOne — QueryOne с явным маппером.
func (t *Tx) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error) {
	var zero T
	items, err := t.QueryUsing(ctx, mapper, query, args...)
	if err != nil {
		return zero, err
	}
	if len(items) == 0 {
		return zero, ErrNoRows
	}
	return items[0], nil
}
