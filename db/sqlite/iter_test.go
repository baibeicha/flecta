package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/baibeicha/flecta/db"
)

func TestQueryIterEarlyBreak(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	var names []string
	for u, err := range d.QueryIter[user](ctx, `SELECT id, name, email, created_at FROM users ORDER BY id`) {
		if err != nil {
			t.Fatalf("iter: %v", err)
		}
		names = append(names, u.Name)
		break
	}
	if len(names) != 1 || names[0] != "Ann" {
		t.Fatalf("iter names = %v, want [Ann]", names)
	}

	// MaxOpen=1: следующий запрос пройдёт только если rows закрыты на break.
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	count, err := d.QueryOne[int64](checkCtx, `SELECT COUNT(*) FROM users`)
	if err != nil {
		t.Fatalf("query after early break: %v", err)
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}

	// Полный проход после раннего break.
	var all []string
	for u, err := range d.QueryIter[user](ctx, `SELECT id, name, email, created_at FROM users ORDER BY id`) {
		if err != nil {
			t.Fatalf("second iter: %v", err)
		}
		all = append(all, u.Name)
	}
	if len(all) != 2 || all[0] != "Ann" || all[1] != "Bob" {
		t.Fatalf("second iter names = %v, want [Ann Bob]", all)
	}
}

func TestQueryIterNamedAndUsing(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	var names []string
	for u, err := range d.QueryIter[user](ctx,
		`SELECT id, name, email, created_at FROM users WHERE id >= :min ORDER BY id`,
		db.Named{"min": int64(2)}) {
		if err != nil {
			t.Fatalf("named iter: %v", err)
		}
		names = append(names, u.Name)
	}
	if len(names) != 1 || names[0] != "Bob" {
		t.Fatalf("named iter names = %v, want [Bob]", names)
	}

	type iterUser struct {
		ID   int64  `db:"id"`
		Name string `db:"name"`
	}
	mapper := db.MapperFunc[iterUser](func(_ context.Context, row db.Row) (iterUser, error) {
		var u iterUser
		if err := row.Scan(&u.ID, &u.Name); err != nil {
			return u, err
		}
		u.Name = "mapped:" + u.Name
		return u, nil
	})

	var mapped []string
	for u, err := range d.QueryIterUsing[iterUser](ctx, mapper,
		`SELECT id, name FROM users ORDER BY id`) {
		if err != nil {
			t.Fatalf("using iter: %v", err)
		}
		mapped = append(mapped, u.Name)
	}
	if len(mapped) != 2 || mapped[0] != "mapped:Ann" || mapped[1] != "mapped:Bob" {
		t.Fatalf("mapped names = %v", mapped)
	}
}

func TestQueryIterErrors(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	var got error
	for _, err := range d.QueryIter[int64](ctx, `SELECT * FROM missing_table`) {
		got = err
	}
	if got == nil {
		t.Fatal("query error must be returned via Seq2")
	}

	boom := errors.New("mapper exploded")
	mapper := db.MapperFunc[int64](func(context.Context, db.Row) (int64, error) {
		return 0, boom
	})
	got = nil
	for _, err := range d.QueryIterUsing[int64](ctx, mapper, `SELECT id FROM users ORDER BY id`) {
		got = err
	}
	if !errors.Is(got, boom) {
		t.Fatalf("mapper error = %v, want %v", got, boom)
	}

	got = nil
	for _, err := range d.QueryIter[int64](ctx, `SELECT id FROM users WHERE id = :missing`, db.Named{"id": 1}) {
		got = err
	}
	if got == nil {
		t.Fatal("named argument error must be returned via Seq2")
	}

	var zeroErr error
	for _, err := range d.QueryIterUsing[user](ctx, nil, `SELECT 1`) {
		zeroErr = err
	}
	if zeroErr == nil {
		t.Fatal("nil mapper must be returned via Seq2")
	}
}

func TestTxQueryIterEarlyBreak(t *testing.T) {
	d := openDB(t)
	seedUsers(t, d)
	ctx := context.Background()

	err := d.Tx(ctx, func(tx *db.Tx) error {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		n := 0
		for u, err := range tx.QueryIter[user](checkCtx, `SELECT id, name, email, created_at FROM users ORDER BY id`) {
			if err != nil {
				return err
			}
			if u.Name == "" {
				return fmt.Errorf("empty name")
			}
			n++
			break
		}
		if n != 1 {
			return fmt.Errorf("iterated %d rows, want 1", n)
		}
		// Ранний break должен закрыть rows, иначе запрос ниже зависнет.
		count, err := tx.QueryOne[int64](checkCtx, `SELECT COUNT(*) FROM users`)
		if err != nil {
			return err
		}
		if count != 2 {
			return fmt.Errorf("count = %d, want 2", count)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
