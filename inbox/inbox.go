// Package inbox — идемпотентная обработка входящих сообщений.
//
// Ключ сообщения пишется в таблицу в той же транзакции, что и бизнес-эффект
// обработчика. Повторная доставка (at-least-once) не приводит к повторной
// обработке: вставка ключа упирается в PRIMARY KEY, транзакция откатывается,
// Handle возвращает (false, nil). Если обработчик вернул ошибку, ключ тоже
// откатывается — сообщение можно обработать ещё раз. Пакет работает поверх
// flecta/db и не зависит от брокера.
package inbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/baibeicha/flecta/db"
)

// DefaultTable — таблица ключей по умолчанию.
const DefaultTable = "flecta_inbox"

var tableRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// errDuplicate — внутренний сигнал «ключ уже обработан»: откатывает
// транзакцию и превращается в (false, nil) на выходе Handle.
var errDuplicate = errors.New("inbox: duplicate key")

// Inbox — дедупликация входящих сообщений по ключу.
type Inbox struct {
	db     *db.DB
	table  string
	keyCol string
	log    *slog.Logger
}

// New создаёт inbox. Пустая table означает DefaultTable; имя проверяется по
// строгому шаблону, поэтому не может содержать SQL.
func New(d *db.DB, table string, log *slog.Logger) (*Inbox, error) {
	if d == nil {
		return nil, errors.New("inbox: nil db")
	}
	if table == "" {
		table = DefaultTable
	}
	if !tableRe.MatchString(table) {
		return nil, fmt.Errorf("inbox: invalid table name %q", table)
	}
	// key — зарезервированное слово MySQL, поэтому там колонка key_v.
	col := "key"
	if dialectNameOf(d) == "mysql" {
		col = "key_v"
	}
	return &Inbox{db: d, table: table, keyCol: col, log: log}, nil
}

// dialectNameOf возвращает имя диалекта (пустая строка, если диалекта нет).
func dialectNameOf(d *db.DB) string {
	if d.Dialect() == nil {
		return ""
	}
	return d.Dialect().Name()
}

// Table возвращает имя таблицы ключей.
func (i *Inbox) Table() string { return i.table }

// CreateTableSQL возвращает SQL для создания таблицы идемпотентности
// (совместим с PostgreSQL и SQLite).
func CreateTableSQL(table string) string {
	if table == "" || !tableRe.MatchString(table) {
		table = DefaultTable
	}
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
	key TEXT PRIMARY KEY,
	processed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)`, table)
}

// EnsureTable создаёт таблицу ключей с помощью CreateTableSQL.
func (i *Inbox) EnsureTable(ctx context.Context) error {
	if i == nil || i.db == nil {
		return errors.New("inbox: nil inbox")
	}
	_, err := i.db.Exec(ctx, CreateTableSQL(i.table))
	return err
}

// Handled сообщает, был ли уже обработан ключ key.
func (i *Inbox) Handled(ctx context.Context, key string) (bool, error) {
	if i == nil || i.db == nil {
		return false, errors.New("inbox: nil inbox")
	}
	if key == "" {
		return false, errors.New("inbox: empty key")
	}
	n, err := i.db.QueryOne[int64](ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = :key`, i.table, i.keyCol), db.Named{"key": key})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Migrate создаёт таблицу ключей под текущий диалект.
func (i *Inbox) Migrate(ctx context.Context) error {
	var ddl string
	switch dialectNameOf(i.db) {
	case "postgres":
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			key TEXT PRIMARY KEY,
			created_at TIMESTAMPTZ NOT NULL
		)`, i.table)
	case "mysql":
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			key_v VARCHAR(255) NOT NULL PRIMARY KEY,
			created_at DATETIME(6) NOT NULL
		)`, i.table)
	default: // sqlite
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			key TEXT PRIMARY KEY,
			created_at TIMESTAMP NOT NULL
		)`, i.table)
	}
	_, err := i.db.Exec(ctx, ddl)
	return err
}

// Handle выполняет fn не более одного раза для ключа key.
//
// Возвращает (true, nil), если обработчик выполнен и транзакция закоммичена;
// (false, nil) — ключ уже обработан (дубликат); (false, err) — ошибка вставки
// ключа или ошибка fn, в этом случае транзакция откатывается целиком, включая
// запись ключа, поэтому сообщение можно обработать повторно.
func (i *Inbox) Handle(ctx context.Context, key string, fn func(context.Context, *db.Tx) error) (bool, error) {
	if key == "" {
		return false, errors.New("inbox: empty key")
	}
	if fn == nil {
		return false, errors.New("inbox: nil handler")
	}

	handled := false
	err := i.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`INSERT INTO %s(%s, created_at) VALUES (:key, :ts)`, i.table, i.keyCol),
			db.Named{"key": key, "ts": time.Now()}); err != nil {
			if isDuplicate(err) {
				return errDuplicate
			}
			return fmt.Errorf("inbox: insert key %q: %w", key, err)
		}
		if err := fn(ctx, tx); err != nil {
			return err
		}
		handled = true
		return nil
	})
	if errors.Is(err, errDuplicate) {
		if i.log != nil {
			i.log.DebugContext(ctx, "inbox: duplicate skipped", "table", i.table, "key", key)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return handled, nil
}

// isDuplicate распознаёт нарушение UNIQUE/PRIMARY KEY по тексту ошибки:
// SQLite — «UNIQUE constraint failed», Postgres — SQLSTATE 23505,
// MySQL — ошибка 1062.
func isDuplicate(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "unique constraint failed"): // sqlite
		return true
	case strings.Contains(msg, "sqlstate 23505"), // postgres
		strings.Contains(msg, "duplicate key value violates unique constraint"):
		return true
	case strings.Contains(msg, "error 1062"), // mysql
		strings.Contains(msg, "duplicate entry"):
		return true
	}
	return false
}
