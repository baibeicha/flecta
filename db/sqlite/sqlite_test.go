package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/sqlite"
)

type user struct {
	ID        int64     `db:"id"`
	Name      string    `db:"name"`
	Email     *string   `db:"email"`
	CreatedAt time.Time `db:"created_at"`
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func openDB(tb testing.TB, opts ...db.Option) *db.DB {
	tb.Helper()
	sqlite.Enable()
	cfg := &db.Section{
		Driver:  "sqlite",
		DSN:     config.Secret(fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(tb.Name(), "/", "_"))),
		MaxOpen: 1,
		MaxIdle: 1,
	}
	d, err := db.Open(context.Background(), cfg, discardLogger(), opts...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

func seedUsers(tb testing.TB, d *db.DB) {
	tb.Helper()
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		email TEXT,
		created_at TIMESTAMP NOT NULL
	)`); err != nil {
		tb.Fatal(err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO users(id, name, email, created_at) VALUES (:id, :name, :email, :created_at)`,
		db.Named{"id": 1, "name": "Ann", "email": "ann@example.com", "created_at": time.Now()}); err != nil {
		tb.Fatal(err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO users(id, name, email, created_at) VALUES (:id, :name, :email, :created_at)`,
		db.Named{"id": 2, "name": "Bob", "email": nil, "created_at": time.Now()}); err != nil {
		tb.Fatal(err)
	}
}

func TestQueryAutoMapper(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	users, err := d.Query[user](ctx, `SELECT id, name, email, created_at FROM users ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 {
		t.Fatalf("users: %d", len(users))
	}
	if users[0].Name != "Ann" || users[0].Email == nil || *users[0].Email != "ann@example.com" {
		t.Fatalf("user[0]: %+v", users[0])
	}
	if users[1].Email != nil {
		t.Fatalf("NULL must map to nil: %+v", users[1])
	}

	one, err := d.QueryOne[user](ctx, `SELECT id, name, email, created_at FROM users WHERE id = :id`, db.Named{"id": 2})
	if err != nil {
		t.Fatal(err)
	}
	if one.Name != "Bob" {
		t.Fatalf("one: %+v", one)
	}
}

func TestQueryScalar(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)

	count, err := d.QueryOne[int64](context.Background(), `SELECT COUNT(*) FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("count = %d", count)
	}
}

func TestQueryOneNoRows(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)

	_, err := d.QueryOne[user](context.Background(), `SELECT id, name, email, created_at FROM users WHERE id = 99`)
	if !errors.Is(err, db.ErrNoRows) || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want ErrNoRows, got %v", err)
	}
}

func TestNamedErrors(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()

	if _, err := d.Query[user](ctx, `SELECT id FROM users WHERE id = :missing`, db.Named{"id": 1}); err == nil {
		t.Fatal("missing named argument must fail")
	}
	if _, err := d.Query[user](ctx, `SELECT id FROM users WHERE id = :id`, db.Named{"id": 1, "extra": 2}); err == nil {
		t.Fatal("unused named argument must fail")
	}
	if _, err := d.Query[user](ctx, `SELECT id FROM users WHERE id = :id AND name = ?`, db.Named{"id": 1}); err == nil {
		t.Fatal("mixed placeholders must fail")
	}
}

type regUser struct {
	ID   int64  `db:"id"`
	Name string `db:"name"`
}

func TestRegisteredMapper(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)

	db.RegisterMapper[regUser](db.MapperFunc[regUser](func(_ context.Context, row db.Row) (regUser, error) {
		var u regUser
		if err := row.Scan(&u.ID, &u.Name); err != nil {
			return u, err
		}
		u.Name = strings.ToUpper(u.Name)
		return u, nil
	}))

	users, err := d.Query[regUser](context.Background(), `SELECT id, name FROM users ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Name != "ANN" {
		t.Fatalf("registered mapper not used: %+v", users)
	}

	// QueryUsing переопределяет реестр на один вызов
	lower, err := d.QueryUsing[regUser](context.Background(),
		db.MapperFunc[regUser](func(_ context.Context, row db.Row) (regUser, error) {
			var u regUser
			err := row.Scan(&u.ID, &u.Name)
			return u, err
		}),
		`SELECT id, name FROM users ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	if lower[0].Name != "Ann" {
		t.Fatalf("QueryUsing must override registry: %+v", lower)
	}
}

func TestStrictColumns(t *testing.T) {
	d := openDB(t, db.StrictColumns())
	seedUsers(t, d)

	_, err := d.Query[user](context.Background(), `SELECT id, name, email, created_at, 'x' AS unknown_col FROM users`)
	if err == nil || !strings.Contains(err.Error(), "unknown column") {
		t.Fatalf("want unknown column error, got %v", err)
	}

	// без strict — игнорируем
	d2 := openDB(t)
	if _, err := d2.Query[user](context.Background(), `SELECT id, name, email, created_at, 'x' AS unknown_col FROM users`); err != nil {
		t.Fatalf("unknown column must be ignored: %v", err)
	}
}

func TestTxCommitRollback(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	if err := d.Tx(ctx, func(tx *db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (3, 'C', :t)`, db.Named{"t": time.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users WHERE id = 3`); n != 1 {
		t.Fatalf("commit failed: %d", n)
	}

	boom := errors.New("boom")
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (4, 'D', :t)`, db.Named{"t": time.Now()}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
	if n, _ := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users WHERE id = 4`); n != 0 {
		t.Fatalf("rollback failed: %d", n)
	}
}

func TestSavepoints(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	err := d.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (10, 'outer', :t)`, db.Named{"t": time.Now()}); err != nil {
			return err
		}
		nestedErr := tx.Nested(ctx, func(sp *db.Tx) error {
			if _, err := sp.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (11, 'inner', :t)`, db.Named{"t": time.Now()}); err != nil {
				return err
			}
			return errors.New("inner failed")
		})
		if nestedErr == nil {
			return errors.New("nested must fail")
		}
		_, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (12, 'after', :t)`, db.Named{"t": time.Now()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for id, want := range map[int64]bool{10: true, 11: false, 12: true} {
		n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users WHERE id = :id`, db.Named{"id": id})
		if err != nil {
			t.Fatal(err)
		}
		if (n == 1) != want {
			t.Fatalf("id %d: present=%v, want %v", id, n == 1, want)
		}
	}
}

// TestTxPanicRollsBack: паника в Tx-функции откатывает транзакцию в defer и
// не оставляет соединение занятым (пул с MaxOpen=1 снова работает).
func TestTxPanicRollsBack(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic must propagate to the caller")
			}
		}()
		_ = d.Tx(ctx, func(tx *db.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (50, 'panic', :t)`,
				db.Named{"t": time.Now()}); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users WHERE id = 50`); err != nil || n != 0 {
		t.Fatalf("panicking tx must be rolled back: n=%d err=%v", n, err)
	}
	// Соединение вернулось в пул.
	if _, err := d.QueryOne[int64](ctx, `SELECT 1`); err != nil {
		t.Fatalf("pool is unusable after panic: %v", err)
	}
}

// TestNestedPanicRollsBackSavepoint: паника внутри Nested откатывает только
// savepoint (defer), а после recover родительская транзакция продолжает работу
// и коммитится.
func TestNestedPanicRollsBackSavepoint(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	err := d.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (60, 'outer', :t)`,
			db.Named{"t": time.Now()}); err != nil {
			return err
		}

		func() {
			defer func() {
				if recover() == nil {
					t.Error("nested panic must propagate")
				}
			}()
			_ = tx.Nested(ctx, func(sp *db.Tx) error {
				if _, err := sp.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (61, 'inner', :t)`,
					db.Named{"t": time.Now()}); err != nil {
					return err
				}
				panic("inner boom")
			})
		}()

		// Savepoint откатан и освобождён: транзакция жива.
		_, err := tx.Exec(ctx, `INSERT INTO users(id, name, created_at) VALUES (62, 'after', :t)`,
			db.Named{"t": time.Now()})
		return err
	})
	if err != nil {
		t.Fatalf("tx after recovered nested panic: %v", err)
	}

	for id, want := range map[int64]int64{60: 1, 61: 0, 62: 1} {
		n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users WHERE id = :id`, db.Named{"id": id})
		if err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("id %d: count=%d, want %d", id, n, want)
		}
	}
}

func TestHealth(t *testing.T) {
	d := openDB(t)
	if err := d.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkQueryAuto(b *testing.B) {
	d := openDB(b)
	seedUsers(b, d)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.Query[user](ctx, `SELECT id, name, email, created_at FROM users`); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQueryCustomMapper(b *testing.B) {
	d := openDB(b)
	seedUsers(b, d)
	ctx := context.Background()
	mapper := db.MapperFunc[user](func(_ context.Context, row db.Row) (user, error) {
		var u user
		err := row.Scan(&u.ID, &u.Name, &u.Email, &u.CreatedAt)
		return u, err
	})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.QueryUsing[user](ctx, mapper, `SELECT id, name, email, created_at FROM users`); err != nil {
			b.Fatal(err)
		}
	}
}
