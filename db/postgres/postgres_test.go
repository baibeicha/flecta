package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/postgres"
)

// dsnEnv — переменная окружения с DSN тестового PostgreSQL. Если она не
// задана, интеграционные тесты пропускаются (t.Skip) и сеть не трогается.
const dsnEnv = "FLECTA_TEST_POSTGRES_DSN"

type account struct {
	ID        int64     `db:"id"`
	Name      string    `db:"name"`
	Email     *string   `db:"email"`
	Balance   int64     `db:"balance"`
	CreatedAt time.Time `db:"created_at"`
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func ptr[T any](v T) *T { return &v }

// ─── unit-тесты (без сети) ───────────────────────────────────────────────

func TestEnableIdempotent(t *testing.T) {
	// Повторные вызовы не должны паниковать или терять регистрацию.
	postgres.Enable()
	postgres.Enable()
	postgres.Enable()
}

func TestOpenRequiresDSN(t *testing.T) {
	postgres.Enable()
	_, err := db.Open(context.Background(), &db.Section{Driver: "postgres"}, discardLogger())
	if err == nil {
		t.Fatal("empty DSN must fail")
	}
	if !strings.Contains(err.Error(), "required") {
		t.Fatalf("want required error, got %v", err)
	}
}

func TestOpenInvalidDSNRegisteredDriver(t *testing.T) {
	postgres.Enable()
	// Синтаксически неверный DSN: pgx отвергает его при разборе, без сети.
	// Ошибка не должна быть «driver not registered» — это доказывает, что
	// Enable зарегистрировал opener, а db.Open дошёл до него.
	_, err := db.Open(context.Background(), &db.Section{Driver: "postgres", DSN: "definitely not a dsn"}, discardLogger())
	if err == nil {
		t.Fatal("invalid DSN must fail")
	}
	if strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("postgres driver is not registered: %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestOpenRejectsInsecureDSN(t *testing.T) {
	postgres.Enable()
	// Проверка выполняется до открытия пула и сети: sslmode=disable без
	// allow_insecure_dsn — ошибка конфигурации.
	_, err := db.Open(context.Background(), &db.Section{
		Driver: "postgres",
		DSN:    "postgres://user:pass@127.0.0.1:5432/app?sslmode=disable",
	}, discardLogger())
	if err == nil {
		t.Fatal("insecure DSN must fail")
	}
	if !strings.Contains(err.Error(), "allow_insecure_dsn") {
		t.Fatalf("error must mention allow_insecure_dsn: %v", err)
	}
	if strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("postgres driver is not registered: %v", err)
	}
}

// ─── интеграционные тесты (FLECTA_TEST_POSTGRES_DSN) ─────────────────────

// openIntegration открывает пул под DSN из окружения или пропускает тест.
func openIntegration(tb testing.TB) *db.DB {
	tb.Helper()
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		tb.Skipf("%s is not set: skipping PostgreSQL integration test", dsnEnv)
	}
	postgres.Enable()
	d, err := db.Open(tb.Context(), &db.Section{
		Driver:  "postgres",
		DSN:     config.Secret(dsn),
		MaxOpen: 1, // одна сессия: TEMP-таблица видна всем запросам теста
		MaxIdle: 1,
		// Тестовая база обычно поднята локально без TLS (sslmode=disable),
		// поэтому проверка TLS здесь осознанно отключена.
		AllowInsecureDSN: true,
	}, discardLogger())
	if err != nil {
		tb.Fatalf("db.Open: %v", err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

// tempTable создаёт TEMP-таблицу с именем, производным от t.Name(),
// и регистрирует DROP TABLE IF EXISTS в Cleanup.
func tempTable(tb testing.TB, d *db.DB) string {
	tb.Helper()
	name := "flecta_it_" + ident(tb.Name())
	if len(name) > 63 { // NAMEDATALEN-1 в PostgreSQL
		name = name[:63]
	}
	if _, err := d.Exec(tb.Context(), `CREATE TEMP TABLE `+name+` (
		id         BIGINT PRIMARY KEY,
		name       TEXT NOT NULL,
		email      TEXT,
		balance    BIGINT NOT NULL DEFAULT 0,
		created_at TIMESTAMPTZ NOT NULL
	)`); err != nil {
		tb.Fatalf("create temp table %s: %v", name, err)
	}
	tb.Cleanup(func() {
		// t.Context() уже отменён на момент Cleanup — свой фон.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.Exec(ctx, `DROP TABLE IF EXISTS `+name); err != nil {
			tb.Errorf("drop temp table %s: %v", name, err)
		}
	})
	return name
}

// ident приводит имя теста к безопасному unquoted SQL-идентификатору.
func ident(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// execer — общее подмножество *db.DB и *db.Tx.
type execer interface {
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// insertAccount вставляет строку через db.Named (:id, :name, ... → $1..$5).
func insertAccount(ctx context.Context, ex execer, table string, a account) error {
	_, err := ex.Exec(ctx, `INSERT INTO `+table+` (id, name, email, balance, created_at)
		VALUES (:id, :name, :email, :balance, :created_at)`,
		db.Named{
			"id":         a.ID,
			"name":       a.Name,
			"email":      a.Email,
			"balance":    a.Balance,
			"created_at": a.CreatedAt,
		})
	if err != nil {
		return fmt.Errorf("insert account %d: %w", a.ID, err)
	}
	return nil
}

func countID(tb testing.TB, d *db.DB, table string, id int64) int64 {
	tb.Helper()
	n, err := d.QueryOne[int64](tb.Context(), `SELECT COUNT(*) FROM `+table+` WHERE id = :id`, db.Named{"id": id})
	if err != nil {
		tb.Fatalf("count id %d: %v", id, err)
	}
	return n
}

func TestIntegrationOpen(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()

	if got := d.Dialect().Name(); got != "postgres" {
		t.Fatalf("dialect name = %q, want postgres", got)
	}
	if got := d.Dialect().Placeholder(3); got != "$3" {
		t.Fatalf("placeholder = %q, want $3", got)
	}
	if !d.Dialect().SupportsSavepoints() {
		t.Fatal("postgres must support savepoints")
	}
	if err := d.Health(ctx); err != nil {
		t.Fatalf("health: %v", err)
	}
}

func TestIntegrationNamedInsertAndQuery(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()
	table := tempTable(t, d)

	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := insertAccount(ctx, d, table, account{ID: 1, Name: "Ann", Email: ptr("ann@example.com"), Balance: 100, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := insertAccount(ctx, d, table, account{ID: 2, Name: "Bob", Balance: 0, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	accounts, err := d.Query[account](ctx,
		`SELECT id, name, email, balance, created_at FROM `+table+` WHERE id >= :min ORDER BY id`,
		db.Named{"min": int64(1)})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("accounts: %d, want 2", len(accounts))
	}
	if accounts[0].ID != 1 || accounts[0].Name != "Ann" || accounts[0].Balance != 100 {
		t.Fatalf("accounts[0] = %+v", accounts[0])
	}
	if accounts[0].Email == nil || *accounts[0].Email != "ann@example.com" {
		t.Fatalf("accounts[0].Email = %v", accounts[0].Email)
	}
	if !accounts[0].CreatedAt.Equal(now) {
		t.Fatalf("accounts[0].CreatedAt = %v, want %v", accounts[0].CreatedAt, now)
	}
	if accounts[1].Email != nil {
		t.Fatalf("NULL must map to nil pointer: %+v", accounts[1])
	}

	count, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM `+table)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}

	one, err := d.QueryOne[account](ctx,
		`SELECT id, name, email, balance, created_at FROM `+table+` WHERE name = :name`,
		db.Named{"name": "Bob"})
	if err != nil {
		t.Fatalf("query one: %v", err)
	}
	if one.ID != 2 || one.Name != "Bob" {
		t.Fatalf("one = %+v", one)
	}
}

func TestIntegrationQueryOneNoRows(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()
	table := tempTable(t, d)

	_, err := d.QueryOne[account](ctx,
		`SELECT id, name, email, balance, created_at FROM `+table+` WHERE id = :id`,
		db.Named{"id": int64(42)})
	if !errors.Is(err, db.ErrNoRows) || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want db.ErrNoRows/sql.ErrNoRows, got %v", err)
	}

	// Агрегат всегда возвращает строку, поэтому это не ErrNoRows.
	n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM `+table)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
}

func TestIntegrationTxCommitRollback(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()
	table := tempTable(t, d)
	now := time.Now().UTC().Truncate(time.Microsecond)

	if err := d.Tx(ctx, func(tx *db.Tx) error {
		return insertAccount(ctx, tx, table, account{ID: 10, Name: "committed", CreatedAt: now})
	}); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if n := countID(t, d, table, 10); n != 1 {
		t.Fatalf("committed row missing: count = %d", n)
	}

	boom := errors.New("boom")
	err := d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertAccount(ctx, tx, table, account{ID: 11, Name: "rolled-back", CreatedAt: now}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
	if n := countID(t, d, table, 11); n != 0 {
		t.Fatalf("rolled-back row must be absent: count = %d", n)
	}
}

func TestIntegrationNestedSavepoint(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()
	table := tempTable(t, d)
	now := time.Now().UTC().Truncate(time.Microsecond)

	inner := errors.New("inner failed")
	err := d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertAccount(ctx, tx, table, account{ID: 20, Name: "outer", CreatedAt: now}); err != nil {
			return err
		}
		nestedErr := tx.Nested(ctx, func(sp *db.Tx) error {
			if sp.Depth() != 1 {
				t.Errorf("savepoint depth = %d, want 1", sp.Depth())
			}
			if err := insertAccount(ctx, sp, table, account{ID: 21, Name: "inner", CreatedAt: now}); err != nil {
				return err
			}
			return inner
		})
		if !errors.Is(nestedErr, inner) {
			return fmt.Errorf("nested: %w", nestedErr)
		}
		// После ROLLBACK TO SAVEPOINT родительская транзакция жива.
		return insertAccount(ctx, tx, table, account{ID: 22, Name: "after", CreatedAt: now})
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	if n := countID(t, d, table, 20); n != 1 {
		t.Fatalf("outer insert must be committed: count = %d", n)
	}
	if n := countID(t, d, table, 21); n != 0 {
		t.Fatalf("inner insert must be rolled back: count = %d", n)
	}
	if n := countID(t, d, table, 22); n != 1 {
		t.Fatalf("insert after savepoint rollback must be committed: count = %d", n)
	}

	// Успешный Nested: RELEASE SAVEPOINT фиксирует обе вставки.
	err = d.Tx(ctx, func(tx *db.Tx) error {
		if err := insertAccount(ctx, tx, table, account{ID: 30, Name: "outer-ok", CreatedAt: now}); err != nil {
			return err
		}
		return tx.Nested(ctx, func(sp *db.Tx) error {
			return insertAccount(ctx, sp, table, account{ID: 31, Name: "inner-ok", CreatedAt: now})
		})
	})
	if err != nil {
		t.Fatalf("nested commit: %v", err)
	}
	for _, id := range []int64{30, 31} {
		if n := countID(t, d, table, id); n != 1 {
			t.Fatalf("id %d must be committed after successful nested: count = %d", id, n)
		}
	}
}
