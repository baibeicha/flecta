package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"time"

	"github.com/baibeicha/flecta/db"
)

const (
	dialectPostgres = "postgres"
	dialectSQLite   = "sqlite"
)

// advisoryLockKey — постоянный ключ сессионной advisory-блокировки PostgreSQL:
// FNV-1a 64 от "flecta:migrate". Ключ один на базу, поэтому миграторы разных
// процессов (в том числе разных приложений с общей базой) сериализуются.
var advisoryLockKey = func() int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("flecta:migrate"))
	return int64(h.Sum64())
}()

// executor — общий минимум для *sql.Conn и *sql.Tx.
type executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// appliedRecord — запись из flecta_schema_migrations.
type appliedRecord struct {
	name     string
	checksum string
}

// appliedMigration — применённая версия и время её применения.
type appliedMigration struct {
	migration
	dur time.Duration
}

// apply выбирает стратегию блокировки по диалекту.
func (m *Migrator) apply(ctx context.Context, files []migration) error {
	switch m.dialect.Name() {
	case dialectPostgres:
		return m.applyPostgres(ctx, files)
	case dialectSQLite:
		return m.applySQLite(ctx, files)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownDialect, m.dialect.Name())
	}
}

// applySQLite выполняет все миграции в одной транзакции BEGIN IMMEDIATE на
// выделенном соединении. Ошибка откатывает весь пакет.
func (m *Migrator) applySQLite(ctx context.Context, files []migration) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// Контекст мог быть отменён: откат должен пройти всё равно.
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(rollbackCtx, "ROLLBACK"); err != nil {
			m.log.WarnContext(ctx, "migrate: rollback failed", "err", err)
		}
	}()

	applied, err := m.applyBatch(ctx, conn, files)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true

	for _, item := range applied {
		m.logApplied(ctx, item.migration, item.dur)
	}
	return nil
}

// applyPostgres берёт сессионную advisory-блокировку на выделенном соединении
// и применяет каждую миграцию в отдельной транзакции: частичный сбой файла не
// оставляет схему наполовину изменённой, а уже закоммиченные версии не
// откатываются. Блокировка снимается после завершения (и гарантированно
// освобождается при закрытии соединения).
func (m *Migrator) applyPostgres(ctx context.Context, files []migration) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", advisoryLockKey); err != nil {
		return fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", advisoryLockKey); err != nil {
			m.log.WarnContext(unlockCtx, "migrate: release advisory lock failed", "err", err)
		}
	}()

	if err := m.ensureTable(ctx, conn); err != nil {
		return err
	}
	records, err := m.readApplied(ctx, conn)
	if err != nil {
		return err
	}
	pending, err := m.pending(ctx, files, records)
	if err != nil {
		return err
	}

	for _, mg := range pending {
		if err := m.applyPostgresMigration(ctx, conn, mg); err != nil {
			return err
		}
	}
	return nil
}

// applyPostgresMigration применяет один файл в транзакции вместе с записью
// в таблицу учёта.
func (m *Migrator) applyPostgresMigration(ctx context.Context, conn *sql.Conn, mg migration) error {
	start := time.Now()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %q: %w", mg.path, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if err := m.execStatements(ctx, tx, mg); err != nil {
		return err
	}
	if err := m.record(ctx, tx, mg); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %q: %w", mg.path, err)
	}
	committed = true

	m.logApplied(ctx, mg, time.Since(start))
	return nil
}

// applyBatch создаёт таблицу учёта, проверяет checksum, применяет недостающие
// версии и пишет их в таблицу. Вызывающий владеет транзакцией.
func (m *Migrator) applyBatch(ctx context.Context, q executor, files []migration) ([]appliedMigration, error) {
	if err := m.ensureTable(ctx, q); err != nil {
		return nil, err
	}
	records, err := m.readApplied(ctx, q)
	if err != nil {
		return nil, err
	}
	pending, err := m.pending(ctx, files, records)
	if err != nil {
		return nil, err
	}

	out := make([]appliedMigration, 0, len(pending))
	for _, mg := range pending {
		start := time.Now()
		if err := m.execStatements(ctx, q, mg); err != nil {
			return nil, err
		}
		if err := m.record(ctx, q, mg); err != nil {
			return nil, err
		}
		out = append(out, appliedMigration{migration: mg, dur: time.Since(start)})
	}
	return out, nil
}

// ensureTable создаёт таблицу учёта, если её ещё нет.
func (m *Migrator) ensureTable(ctx context.Context, q executor) error {
	if _, err := q.ExecContext(ctx, createTableSQL); err != nil {
		return fmt.Errorf("create %s: %w", tableName, err)
	}
	return nil
}

// execStatements выполняет statement'ы одного файла по порядку.
func (m *Migrator) execStatements(ctx context.Context, q executor, mg migration) error {
	for i, stmt := range splitStatements(mg.sql) {
		if _, err := q.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s: statement %d: %w", mg.path, i+1, err)
		}
	}
	return nil
}

// record фиксирует применённую версию.
func (m *Migrator) record(ctx context.Context, q executor, mg migration) error {
	if _, err := q.ExecContext(ctx, m.insertSQL,
		mg.version, mg.name, mg.checksum, time.Now().UTC()); err != nil {
		return fmt.Errorf("record %s: %w", mg.path, err)
	}
	return nil
}

// readApplied читает уже применённые версии.
func (m *Migrator) readApplied(ctx context.Context, q executor) (map[int64]appliedRecord, error) {
	rows, err := q.QueryContext(ctx, "SELECT version, name, checksum FROM "+tableName+" ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", tableName, err)
	}
	defer rows.Close()

	out := map[int64]appliedRecord{}
	for rows.Next() {
		var (
			version  int64
			name     string
			checksum string
		)
		if err := rows.Scan(&version, &name, &checksum); err != nil {
			return nil, fmt.Errorf("scan %s: %w", tableName, err)
		}
		out[version] = appliedRecord{name: name, checksum: checksum}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", tableName, err)
	}
	return out, nil
}

// pending сверяет checksum применённых версий и возвращает неприменённые.
// Расхождения и (по умолчанию) версии без файла собираются в одну ошибку: новые
// версии в этом случае не применяются. Отсутствие файла — ErrMissingMigration,
// если не выставлен AllowMissingMigrations: тогда версия только логируется
// предупреждением и показывается в Status как Missing.
func (m *Migrator) pending(ctx context.Context, files []migration, applied map[int64]appliedRecord) ([]migration, error) {
	seen := make(map[int64]bool, len(files))
	pending := make([]migration, 0, len(files))
	var errs []error

	for _, file := range files {
		seen[file.version] = true
		rec, ok := applied[file.version]
		if !ok {
			pending = append(pending, file)
			continue
		}
		if rec.checksum != file.checksum {
			errs = append(errs, fmt.Errorf(
				"%w: version %d (%s): applied %s, file %s",
				ErrChecksumMismatch, file.version, file.name, rec.checksum, file.checksum))
		}
	}

	orphans := make([]int64, 0, len(applied))
	for version := range applied {
		if !seen[version] {
			orphans = append(orphans, version)
		}
	}
	sort.Slice(orphans, func(i, j int) bool { return orphans[i] < orphans[j] })
	for _, version := range orphans {
		if !m.AllowMissingMigrations {
			errs = append(errs, fmt.Errorf("%w: version %d (%s)",
				ErrMissingMigration, version, applied[version].name))
			continue
		}
		m.warn(ctx, "migrate: applied version has no file",
			"version", version, "name", applied[version].name)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return pending, nil
}

// tableExists проверяет наличие таблицы учёта без её создания.
func (m *Migrator) tableExists(ctx context.Context, q executor) (bool, error) {
	var (
		query string
		args  []any
	)
	switch m.dialect.Name() {
	case dialectPostgres:
		query = `SELECT COUNT(*) FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_name = $1`
		args = []any{tableName}
	case dialectSQLite:
		query = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`
		args = []any{tableName}
	default:
		return false, fmt.Errorf("%w: %q", ErrUnknownDialect, m.dialect.Name())
	}

	var count int
	if err := q.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return false, fmt.Errorf("check %s: %w", tableName, err)
	}
	return count > 0, nil
}

// insertStatement строит INSERT под плейсхолдеры диалекта.
func insertStatement(dialect db.Dialect) string {
	return fmt.Sprintf(
		"INSERT INTO %s (version, name, checksum, applied_at) VALUES (%s, %s, %s, %s)",
		tableName,
		dialect.Placeholder(1), dialect.Placeholder(2),
		dialect.Placeholder(3), dialect.Placeholder(4),
	)
}
