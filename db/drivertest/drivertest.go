// Package drivertest — контрактные проверки SQL-драйвера для flecta/db.
//
// Run проверяет базовое поведение *db.DB, не зависящее от конкретной СУБД:
// Named CRUD, Query/QueryOne, транзакции commit/rollback, savepoint'ы (если
// диалект их поддерживает), NULL/*string и time.Time. SQL намеренно
// переносимый, поэтому helper подходит для SQLite, PostgreSQL и MySQL.
package drivertest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/db"
)

// user — модель для проверки автомаппинга, NULL и времени.
type user struct {
	ID        int64     `db:"id"`
	Name      string    `db:"name"`
	Email     *string   `db:"email"`
	CreatedAt time.Time `db:"created_at"`
}

// Run выполняет контрактные проверки на соединении d.
//
// Тест создаёт собственную таблицу (с уникальным именем от t.Name()),
// наполняет её и удаляет в Cleanup. Повторный Run на том же *db.DB безопасен.
func Run(t *testing.T, d *db.DB) {
	t.Helper()
	if d == nil {
		t.Fatal("drivertest: nil DB")
	}
	if d.Dialect() == nil {
		t.Fatal("drivertest: nil dialect")
	}

	ctx := t.Context()
	table := tableName(t)

	if _, err := d.Exec(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
		t.Fatalf("drivertest: drop table: %v", err)
	}
	t.Cleanup(func() {
		// t.Context() уже отменён на момент Cleanup — свой фон.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.Exec(cleanupCtx, `DROP TABLE IF EXISTS `+table); err != nil {
			t.Errorf("drivertest: drop table in cleanup: %v", err)
		}
	})
	if _, err := d.Exec(ctx, `CREATE TABLE `+table+` (
		id         INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		email      TEXT,
		created_at TIMESTAMP NOT NULL
	)`); err != nil {
		t.Fatalf("drivertest: create table: %v", err)
	}

	t.Run("NamedCRUD", func(t *testing.T) { testNamedCRUD(t, d, table) })
	t.Run("Tx", func(t *testing.T) { testTx(t, d, table) })
	t.Run("Savepoints", func(t *testing.T) { testSavepoints(t, d, table) })
}

// tableName строит безопасный unquoted-идентификатор из имени теста.
func tableName(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, r := range strings.ToLower(t.Name()) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	name := "flecta_dt_" + b.String()
	if len(name) > 60 { // запас под лимиты PostgreSQL (63) и MySQL (64)
		name = name[:60]
	}
	return name
}

// execer — общее подмножество *db.DB и *db.Tx.
type execer interface {
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// insertUser вставляет строку через Named-параметры.
func insertUser(ctx context.Context, ex execer, table string, u user) error {
	_, err := ex.Exec(ctx, `INSERT INTO `+table+` (id, name, email, created_at)
		VALUES (:id, :name, :email, :created_at)`,
		db.Named{
			"id":         u.ID,
			"name":       u.Name,
			"email":      u.Email,
			"created_at": u.CreatedAt,
		})
	if err != nil {
		return fmt.Errorf("insert user %d: %w", u.ID, err)
	}
	return nil
}

// countID возвращает число строк с указанным id.
func countID(tb testing.TB, d *db.DB, table string, id int64) int64 {
	tb.Helper()
	n, err := d.QueryOne[int64](tb.Context(),
		`SELECT COUNT(*) FROM `+table+` WHERE id = :id`, db.Named{"id": id})
	if err != nil {
		tb.Fatalf("drivertest: count id %d: %v", id, err)
	}
	return n
}

func testNamedCRUD(t *testing.T, d *db.DB, table string) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	annEmail := "ann@example.com"

	ann := user{ID: 1, Name: "Ann", Email: &annEmail, CreatedAt: now}
	bob := user{ID: 2, Name: "Bob", Email: nil, CreatedAt: now}
	for _, u := range []user{ann, bob} {
		if err := insertUser(ctx, d, table, u); err != nil {
			t.Fatal(err)
		}
	}

	users, err := d.Query[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` ORDER BY id`)
	if err != nil {
		t.Fatalf("drivertest: query: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("drivertest: users = %d, want 2", len(users))
	}
	if users[0].ID != 1 || users[0].Name != "Ann" {
		t.Fatalf("drivertest: users[0] = %+v", users[0])
	}
	if users[0].Email == nil || *users[0].Email != annEmail {
		t.Fatalf("drivertest: non-NULL *string = %v, want %q", users[0].Email, annEmail)
	}
	if users[1].Email != nil {
		t.Fatalf("drivertest: NULL must map to nil *string, got %v", *users[1].Email)
	}
	if users[0].CreatedAt.IsZero() {
		t.Fatal("drivertest: time.Time is zero after round-trip")
	}
	if delta := users[0].CreatedAt.Sub(now); delta < -time.Second || delta > time.Second {
		t.Fatalf("drivertest: time round-trip = %v, want ~%v (delta %v)", users[0].CreatedAt, now, delta)
	}

	one, err := d.QueryOne[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(2)})
	if err != nil {
		t.Fatalf("drivertest: query one: %v", err)
	}
	if one.ID != 2 || one.Name != "Bob" {
		t.Fatalf("drivertest: query one = %+v", one)
	}

	count, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM `+table)
	if err != nil {
		t.Fatalf("drivertest: count: %v", err)
	}
	if count != 2 {
		t.Fatalf("drivertest: count = %d, want 2", count)
	}

	if _, err := d.QueryOne[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(99)}); !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("drivertest: want db.ErrNoRows, got %v", err)
	}

	res, err := d.Exec(ctx,
		`UPDATE `+table+` SET name = :name, email = :email WHERE id = :id`,
		db.Named{"name": "Anna", "email": &annEmail, "id": int64(1)})
	if err != nil {
		t.Fatalf("drivertest: update: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("drivertest: update affected = %d, err = %v, want 1", n, err)
	}
	updated, err := d.QueryOne[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(1)})
	if err != nil {
		t.Fatalf("drivertest: query updated: %v", err)
	}
	if updated.Name != "Anna" {
		t.Fatalf("drivertest: updated name = %q, want Anna", updated.Name)
	}

	// UPDATE ... NULL через nil-указатель.
	if _, err := d.Exec(ctx, `UPDATE `+table+` SET email = :email WHERE id = :id`,
		db.Named{"email": (*string)(nil), "id": int64(2)}); err != nil {
		t.Fatalf("drivertest: update NULL: %v", err)
	}
	updatedBob, err := d.QueryOne[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(2)})
	if err != nil {
		t.Fatalf("drivertest: query NULL: %v", err)
	}
	if updatedBob.Email != nil {
		t.Fatalf("drivertest: updated NULL *string = %v, want nil", updatedBob.Email)
	}

	res, err = d.Exec(ctx, `DELETE FROM `+table+` WHERE id = :id`, db.Named{"id": int64(1)})
	if err != nil {
		t.Fatalf("drivertest: delete: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("drivertest: delete affected = %d, err = %v, want 1", n, err)
	}
	if _, err := d.QueryOne[user](ctx,
		`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(1)}); !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("drivertest: deleted row must be absent, got %v", err)
	}
}

func testTx(t *testing.T, d *db.DB, table string) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	if err := d.Tx(ctx, func(tx *db.Tx) error {
		return insertUser(ctx, tx, table, user{ID: 10, Name: "tx-committed", CreatedAt: now})
	}); err != nil {
		t.Fatalf("drivertest: commit tx: %v", err)
	}
	if n := countID(t, d, table, 10); n != 1 {
		t.Fatalf("drivertest: committed row count = %d, want 1", n)
	}

	// Чтение внутри транзакции через Query/QueryOne.
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		rows, err := tx.Query[user](ctx,
			`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
			db.Named{"id": int64(10)})
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].Name != "tx-committed" {
			return fmt.Errorf("tx query = %+v", rows)
		}
		one, err := tx.QueryOne[user](ctx,
			`SELECT id, name, email, created_at FROM `+table+` WHERE id = :id`,
			db.Named{"id": int64(10)})
		if err != nil {
			return err
		}
		if one.ID != 10 {
			return fmt.Errorf("tx query one id = %d", one.ID)
		}
		return nil
	}); err != nil {
		t.Fatalf("drivertest: read tx: %v", err)
	}

	boom := errors.New("drivertest: rollback")
	err := d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertUser(ctx, tx, table, user{ID: 11, Name: "tx-rolled-back", CreatedAt: now}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("drivertest: want rollback error %v, got %v", boom, err)
	}
	if n := countID(t, d, table, 11); n != 0 {
		t.Fatalf("drivertest: rolled-back row count = %d, want 0", n)
	}
}

func testSavepoints(t *testing.T, d *db.DB, table string) {
	if !d.Dialect().SupportsSavepoints() {
		t.Skip("drivertest: dialect does not support savepoints")
	}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	inner := errors.New("drivertest: inner failure")
	err := d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertUser(ctx, tx, table, user{ID: 20, Name: "outer", CreatedAt: now}); err != nil {
			return err
		}
		nestedErr := tx.Nested(ctx, func(sp *db.Tx) error {
			if sp.Depth() != 1 {
				return fmt.Errorf("savepoint depth = %d, want 1", sp.Depth())
			}
			if err := insertUser(ctx, sp, table, user{ID: 21, Name: "inner", CreatedAt: now}); err != nil {
				return err
			}
			return inner
		})
		if !errors.Is(nestedErr, inner) {
			return fmt.Errorf("nested error = %v, want %v", nestedErr, inner)
		}
		// После ROLLBACK TO SAVEPOINT родительская транзакция жива.
		return insertUser(ctx, tx, table, user{ID: 22, Name: "after", CreatedAt: now})
	})
	if err != nil {
		t.Fatalf("drivertest: savepoint tx: %v", err)
	}
	for id, want := range map[int64]int64{20: 1, 21: 0, 22: 1} {
		if n := countID(t, d, table, id); n != want {
			t.Fatalf("drivertest: id %d count = %d, want %d", id, n, want)
		}
	}

	// Успешный Nested фиксирует обе вставки.
	err = d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertUser(ctx, tx, table, user{ID: 30, Name: "outer-ok", CreatedAt: now}); err != nil {
			return err
		}
		return tx.Nested(ctx, func(sp *db.Tx) error {
			return insertUser(ctx, sp, table, user{ID: 31, Name: "inner-ok", CreatedAt: now})
		})
	})
	if err != nil {
		t.Fatalf("drivertest: successful savepoint tx: %v", err)
	}
	for _, id := range []int64{30, 31} {
		if n := countID(t, d, table, id); n != 1 {
			t.Fatalf("drivertest: id %d count = %d, want 1", id, n)
		}
	}
}
