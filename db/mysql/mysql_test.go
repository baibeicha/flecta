package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/mysql"
)

// dsnEnv — переменная окружения с DSN тестового MySQL. Если она не задана,
// интеграционные тесты пропускаются (t.Skip) и сеть не трогается.
const dsnEnv = "FLECTA_TEST_MYSQL_DSN"

// garbageDSN синтаксически неверен: go-sql-driver отвергает его при разборе,
// не пытаясь открыть соединение.
const garbageDSN = "definitely not a dsn"

// unreachableDSN корректен синтаксически, но ведёт на закрытый порт: sql.Open
// проходит, а Ping падает — значит db.Open дошёл до пула.
const unreachableDSN = "flecta:flecta@tcp(127.0.0.1:1)/flecta?timeout=1s"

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
	mysql.Enable()
	mysql.Enable()
	mysql.Enable()
}

func TestOpenGarbageDSNRegisteredDriver(t *testing.T) {
	mysql.Enable()
	_, err := db.Open(context.Background(), &db.Section{Driver: "mysql", DSN: garbageDSN}, discardLogger())
	if err == nil {
		t.Fatal("invalid DSN must fail")
	}
	if strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("mysql driver is not registered: %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestOpenRejectsInsecureDSN(t *testing.T) {
	mysql.Enable()
	// unreachableDSN без tls: проверка выполняется до открытия пула и сети.
	_, err := db.Open(context.Background(), &db.Section{
		Driver: "mysql",
		DSN:    unreachableDSN,
	}, discardLogger())
	if err == nil {
		t.Fatal("insecure DSN must fail")
	}
	if !strings.Contains(err.Error(), "allow_insecure_dsn") {
		t.Fatalf("error must mention allow_insecure_dsn: %v", err)
	}
	if strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("mysql driver is not registered: %v", err)
	}
}

func TestOpenPingError(t *testing.T) {
	mysql.Enable()
	// Драйвер зарегистрирован, DSN разбирается, пул создан — ошибка приходит
	// именно из Ping. DSN без TLS допустим только с AllowInsecureDSN.
	_, err := db.Open(context.Background(), &db.Section{
		Driver:           "mysql",
		DSN:              unreachableDSN,
		AllowInsecureDSN: true,
	}, discardLogger())
	if err == nil {
		t.Fatal("unreachable DSN must fail")
	}
	if strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("mysql driver is not registered: %v", err)
	}
	if !strings.Contains(err.Error(), "ping") {
		t.Fatalf("want ping error from db.Open, got %v", err)
	}
	t.Logf("expected ping failure: %v", err)
}

// ─── интеграционные тесты (FLECTA_TEST_MYSQL_DSN) ────────────────────────

// integrationDSN возвращает DSN из окружения (или пропускает тест), включая
// parseTime: без него драйвер отдаёт DATETIME как []byte и time.Time не
// сканируется.
func integrationDSN(tb testing.TB) string {
	tb.Helper()
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		tb.Skipf("%s is not set: skipping MySQL integration test", dsnEnv)
	}
	cfg, err := gomysql.ParseDSN(dsn)
	if err != nil {
		tb.Fatalf("%s: %v", dsnEnv, err)
	}
	if !cfg.ParseTime {
		cfg.ParseTime = true
		dsn = cfg.FormatDSN()
	}
	return dsn
}

// openIntegration открывает пул под DSN из окружения или пропускает тест.
func openIntegration(tb testing.TB) *db.DB {
	tb.Helper()
	dsn := integrationDSN(tb)
	mysql.Enable()
	d, err := db.Open(tb.Context(), &db.Section{
		Driver:  "mysql",
		DSN:     config.Secret(dsn),
		MaxOpen: 1, // одна сессия: TEMPORARY-таблица видна всем запросам теста
		MaxIdle: 1,
		// Тестовая база обычно поднята локально без TLS, поэтому проверка
		// TLS здесь осознанно отключена.
		AllowInsecureDSN: true,
	}, discardLogger())
	if err != nil {
		tb.Fatalf("db.Open: %v", err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

var tableSeq atomic.Uint32

// tempTable создаёт TEMPORARY-таблицу с уникальным именем и регистрирует
// DROP TEMPORARY TABLE в Cleanup. TEMPORARY-таблицы привязаны к сессии,
// поэтому тесты открывают пул с MaxOpen=1.
func tempTable(tb testing.TB, d *db.DB) string {
	tb.Helper()
	name := tempTableName(tb)
	if _, err := d.Exec(tb.Context(), `CREATE TEMPORARY TABLE `+name+` (
		id         BIGINT       NOT NULL AUTO_INCREMENT PRIMARY KEY,
		name       VARCHAR(100) NOT NULL,
		email      VARCHAR(255) NULL,
		balance    BIGINT       NOT NULL DEFAULT 0,
		created_at DATETIME(6)  NOT NULL
	) ENGINE=InnoDB`); err != nil {
		tb.Fatalf("create temporary table %s: %v", name, err)
	}
	tb.Cleanup(func() {
		// t.Context() уже отменён на момент Cleanup — свой фон.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.Exec(ctx, `DROP TEMPORARY TABLE IF EXISTS `+name); err != nil {
			tb.Errorf("drop temporary table %s: %v", name, err)
		}
	})
	return name
}

// tempTableName — уникальное имя: префикс, имя теста, монотонный счётчик и
// метка времени (лимит идентификатора MySQL — 64 символа).
func tempTableName(tb testing.TB) string {
	suffix := fmt.Sprintf("_%d_%d", time.Now().UnixNano(), tableSeq.Add(1))
	name := "flecta_it_" + ident(tb.Name())
	if limit := 64 - len(suffix); len(name) > limit {
		name = name[:limit]
	}
	return name + suffix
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

// insertAccount вставляет строку через db.Named (:name → ?).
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

	if got := d.Dialect().Name(); got != "mysql" {
		t.Fatalf("dialect name = %q, want mysql", got)
	}
	if got := d.Dialect().Placeholder(3); got != "?" {
		t.Fatalf("placeholder = %q, want ?", got)
	}
	if !d.Dialect().SupportsSavepoints() {
		t.Fatal("mysql must support savepoints")
	}
	if d.Dialect().SupportsReturning() {
		t.Fatal("mysql must not support RETURNING")
	}
	if !d.Dialect().SupportsLastInsertID() {
		t.Fatal("mysql must support LastInsertId")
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
	if err := insertAccount(ctx, d, table, account{ID: 2, Name: "Bob", CreatedAt: now}); err != nil {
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

	// QueryOne[int64]: скалярный маппинг.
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

func TestIntegrationLastInsertID(t *testing.T) {
	d := openIntegration(t)
	ctx := t.Context()
	table := tempTable(t, d)

	res, err := d.Exec(ctx, `INSERT INTO `+table+` (name, balance, created_at) VALUES (:name, :balance, :created_at)`,
		db.Named{"name": "auto", "balance": int64(5), "created_at": time.Now().UTC()})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId: %v", err)
	}
	if id <= 0 {
		t.Fatalf("LastInsertId = %d, want > 0", id)
	}

	name, err := d.QueryOne[string](ctx, `SELECT name FROM `+table+` WHERE id = :id`, db.Named{"id": id})
	if err != nil {
		t.Fatalf("query by LastInsertId: %v", err)
	}
	if name != "auto" {
		t.Fatalf("name = %q, want auto", name)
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
