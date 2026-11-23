package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/baibeicha/flecta/db"
)

// longRecursiveQuery — заведомо долгий запрос: 100M строк рекурсивного CTE.
const longRecursiveQuery = `WITH RECURSIVE cnt(x) AS (
	SELECT 1
	UNION ALL
	SELECT x + 1 FROM cnt WHERE x < 100000000
) SELECT COUNT(*) FROM cnt`

func TestQueryTimeout(t *testing.T) {
	d := openDB(t, db.WithQueryTimeout(20*time.Millisecond))
	ctx := context.Background()

	start := time.Now()
	_, err := d.Query[int64](ctx, longRecursiveQuery)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("long query must fail with query timeout")
	}
	t.Logf("expected query timeout: %v", err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("query timeout did not stop the query: %v", elapsed)
	}

	// Пул остаётся работоспособным после отмены.
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := d.QueryOne[int64](checkCtx, `SELECT 1`); err != nil {
		t.Fatalf("query after timeout: %v", err)
	}
}

func TestQueryTimeoutCtxDeadlinePreserved(t *testing.T) {
	d := openDB(t, db.WithQueryTimeout(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := d.Query[int64](ctx, longRecursiveQuery)
	if err == nil {
		t.Fatal("caller deadline must cancel the long query")
	}
	t.Logf("expected caller deadline: %v", err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
}
