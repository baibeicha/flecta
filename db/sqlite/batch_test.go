package sqlite_test

import (
	"context"
	"strconv"
	"testing"
)

type batchUser struct {
	ID    int64   `db:"id"`
	Name  string  `db:"name"`
	Email *string `db:"email"`
}

func TestInsertBatch(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE batch_users (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		email TEXT
	)`); err != nil {
		t.Fatal(err)
	}

	rows := [][]any{
		{int64(1), "Ann", "ann@example.com"},
		{int64(2), "Bob", nil},
		{int64(3), "Cid", "cid@example.com"},
	}
	n, err := d.InsertBatch(ctx, "batch_users", []string{"id", "name", "email"}, rows)
	if err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}
	if n != 3 {
		t.Fatalf("inserted = %d, want 3", n)
	}

	var got []string
	for u, err := range d.QueryIter[batchUser](ctx,
		`SELECT id, name, email FROM batch_users ORDER BY id`) {
		if err != nil {
			t.Fatalf("query batch rows: %v", err)
		}
		got = append(got, u.Name)
	}
	if len(got) != 3 || got[0] != "Ann" || got[1] != "Bob" || got[2] != "Cid" {
		t.Fatalf("rows = %v", got)
	}

	var bobEmail *string
	if err := d.QueryRowContext(ctx, `SELECT email FROM batch_users WHERE id = 2`).Scan(&bobEmail); err != nil {
		t.Fatalf("scan NULL email: %v", err)
	}
	if bobEmail != nil {
		t.Fatalf("NULL email = %q, want nil", *bobEmail)
	}

	// Пустой batch — 0 без обращения к базе.
	if n, err := d.InsertBatch(ctx, "batch_users", []string{"id", "name", "email"}, nil); err != nil || n != 0 {
		t.Fatalf("empty batch = %d, %v; want 0, nil", n, err)
	}
	if n, err := d.InsertBatch(ctx, "batch_users", []string{"id"}, [][]any{}); err != nil || n != 0 {
		t.Fatalf("empty rows = %d, %v; want 0, nil", n, err)
	}

	// Схема-квалифицированное имя таблицы тоже допустимо.
	if n, err := d.InsertBatch(ctx, "main.batch_users", []string{"id", "name"},
		[][]any{{int64(10), "Dee"}}); err != nil || n != 1 {
		t.Fatalf("qualified table = %d, %v; want 1, nil", n, err)
	}
}

// TestInsertBatchChunksSQLite: SQLite ограничен 999 параметрами на запрос,
// поэтому 1200 строк по 2 колонки должны автоматически разбиться на чанки и
// вставиться целиком.
func TestInsertBatchChunksSQLite(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE chunk_users (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}

	const total = 1200
	rows := make([][]any, total)
	for i := range rows {
		rows[i] = []any{int64(i + 1), "user-" + strconv.Itoa(i+1)}
	}
	// 2 колонки × 999 = максимум 499 строк на чанк; 1200 строк — 3 чанка.
	n, err := d.InsertBatch(ctx, "chunk_users", []string{"id", "name"}, rows)
	if err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}
	if n != total {
		t.Fatalf("inserted = %d, want %d", n, total)
	}
	count, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM chunk_users`)
	if err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatalf("rows = %d, want %d", count, total)
	}
}

// TestInsertBatchChunkAtomicity: каждый чанк — отдельная транзакция. Ошибка во
// втором чанке не откатывает уже вставленный первый.
func TestInsertBatchChunkAtomicity(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE chunk_atomic (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}

	// perChunk = 999/2 = 499: первый чанк — строки 0..498 (id 1..499).
	const total = 600
	rows := make([][]any, total)
	for i := range rows {
		rows[i] = []any{int64(i + 1), "user"}
	}
	// Дубликат id=1 внутри второго чанка.
	rows[500] = []any{int64(1), "duplicate"}

	n, err := d.InsertBatch(ctx, "chunk_atomic", []string{"id", "name"}, rows)
	if err == nil {
		t.Fatal("duplicate key in the second chunk must fail")
	}
	if n != 499 {
		t.Fatalf("inserted before failure = %d, want 499 (first chunk committed)", n)
	}
	count, qerr := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM chunk_atomic`)
	if qerr != nil {
		t.Fatal(qerr)
	}
	if count != 499 {
		t.Fatalf("rows after failed chunk = %d, want 499", count)
	}
}

func TestInsertBatchErrors(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE batch_users (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		table   string
		columns []string
		rows    [][]any
	}{
		{"empty table", "", []string{"id"}, [][]any{{1}}},
		{"injection table", "batch_users; DROP TABLE batch_users", []string{"id"}, [][]any{{1}}},
		{"quoted table", `"batch_users"`, []string{"id"}, [][]any{{1}}},
		{"invalid column", "batch_users", []string{"id, name"}, [][]any{{1, "x"}}},
		{"injection column", "batch_users", []string{"id) VALUES (1); --"}, [][]any{{1}}},
		{"row length", "batch_users", []string{"id", "name"}, [][]any{{1}}},
		{"no columns", "batch_users", nil, [][]any{{1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := d.InsertBatch(ctx, tt.table, tt.columns, tt.rows); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	// После неудачных вызовов таблица жива и пуста.
	n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM batch_users`)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows after rejected batches = %d, want 0", n)
	}
}
