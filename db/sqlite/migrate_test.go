package sqlite_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/migrate"
)

type migrationRecord struct {
	Version  int64  `db:"version"`
	Name     string `db:"name"`
	Checksum string `db:"checksum"`
}

func sha256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func statusFor(t *testing.T, statuses []migrate.Status, version int64) migrate.Status {
	t.Helper()
	for _, st := range statuses {
		if st.Version == version {
			return st
		}
	}
	t.Fatalf("version %d not found in status: %+v", version, statuses)
	return migrate.Status{}
}

func migrationTitles(t *testing.T, d *db.DB) []migrationRecord {
	t.Helper()
	rows, err := d.Query[migrationRecord](context.Background(),
		`SELECT version, name, checksum FROM flecta_schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	return rows
}

func baseMigrations() fstest.MapFS {
	return fstest.MapFS{
		"migrations/0001_users.sql": {Data: []byte(`CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL
		);
		INSERT INTO users(id, name) VALUES (1, 'Ann');`)},
		"migrations/0002_posts.sql": {Data: []byte(`CREATE TABLE posts (
			id INTEGER PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id),
			title TEXT NOT NULL
		);
		INSERT INTO posts(id, user_id, title) VALUES (10, 1, 'Hello; world');`)},
		"migrations/0002_posts.down.sql": {Data: []byte(`DROP TABLE posts;`)},
		"migrations/0003_notes.down.sql": {Data: []byte(`DROP TABLE notes;`)},
		"migrations/README.md":           {Data: []byte("migrations are NNNN_name.sql")},
	}
}

func TestMigrateApplyAndSchemaTable(t *testing.T) {
	d := openDB(t)
	fsys := baseMigrations()
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}

	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users`); err != nil || n != 1 {
		t.Fatalf("users: n=%d err=%v", n, err)
	}
	if name, err := d.QueryOne[string](ctx, `SELECT name FROM users WHERE id = 1`); err != nil || name != "Ann" {
		t.Fatalf("user: name=%q err=%v", name, err)
	}

	// Точка с запятой внутри строки не должна разбить INSERT на два statement'а.
	title, err := d.QueryOne[string](ctx, `SELECT title FROM posts WHERE id = 10`)
	if err != nil || title != "Hello; world" {
		t.Fatalf("post: title=%q err=%v", title, err)
	}

	applied := migrationTitles(t, d)
	if len(applied) != 2 {
		t.Fatalf("applied = %+v, want 2 rows", applied)
	}
	if applied[0].Version != 1 || applied[0].Name != "users" {
		t.Fatalf("applied[0] = %+v", applied[0])
	}
	if applied[1].Version != 2 || applied[1].Name != "posts" {
		t.Fatalf("applied[1] = %+v", applied[1])
	}
	if want := sha256Hex(fsys["migrations/0001_users.sql"].Data); applied[0].Checksum != want {
		t.Fatalf("checksum = %s, want %s", applied[0].Checksum, want)
	}

	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("status = %+v, want 2 entries", statuses)
	}
	wantChecksums := map[int64]string{
		1: sha256Hex(fsys["migrations/0001_users.sql"].Data),
		2: sha256Hex(fsys["migrations/0002_posts.sql"].Data),
	}
	for _, st := range statuses {
		if !st.Applied || st.ChecksumMismatch || st.Missing || st.AppliedChecksum != "" {
			t.Fatalf("unexpected status: %+v", st)
		}
		if st.Checksum != wantChecksums[st.Version] {
			t.Fatalf("status checksum mismatch: %+v", st)
		}
	}
}

func TestMigrateInitIdempotent(t *testing.T) {
	d := openDB(t)
	fsys := fstest.MapFS{
		"migrations/0001_seed.sql": {Data: []byte(`CREATE TABLE counters (n INTEGER NOT NULL);
			INSERT INTO counters(n) VALUES (1);`)},
	}
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := m.Init(ctx); err != nil {
			t.Fatalf("init #%d: %v", i+1, err)
		}
	}

	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM counters`); err != nil || n != 1 {
		t.Fatalf("migration re-applied: n=%d err=%v", n, err)
	}
	if n := len(migrationTitles(t, d)); n != 1 {
		t.Fatalf("applied rows = %d, want 1", n)
	}

	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(statuses) != 1 || !statuses[0].Applied {
		t.Fatalf("status: %+v", statuses)
	}
}

func TestMigrateChecksumMismatch(t *testing.T) {
	d := openDB(t)
	fsys := baseMigrations()
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	appliedBefore := migrationTitles(t, d)
	originalUsers := fsys["migrations/0001_users.sql"].Data

	// Меняем уже применённую миграцию и добавляем новую: Init обязан
	// остановиться до применения новых версий.
	fsys["migrations/0001_users.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE users (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL
	);
	INSERT INTO users(id, name) VALUES (1, 'Ann');
	-- changed`)}
	fsys["migrations/0003_late.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE late (id INTEGER PRIMARY KEY);`)}

	err = m.Init(ctx)
	if !errors.Is(err, migrate.ErrChecksumMismatch) {
		t.Fatalf("want ErrChecksumMismatch, got %v", err)
	}

	appliedAfter := migrationTitles(t, d)
	if len(appliedAfter) != len(appliedBefore) {
		t.Fatalf("new migration applied despite mismatch: %+v", appliedAfter)
	}
	if n, err := d.QueryOne[int64](ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'late'`); err != nil || n != 0 {
		t.Fatalf("late table must not exist: n=%d err=%v", n, err)
	}

	// Status не падает, а показывает расхождение.
	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status must not fail on mismatch: %v", err)
	}
	changed := statusFor(t, statuses, 1)
	if !changed.Applied || !changed.ChecksumMismatch {
		t.Fatalf("status[1] = %+v", changed)
	}
	if changed.Checksum != sha256Hex(fsys["migrations/0001_users.sql"].Data) {
		t.Fatalf("status[1].Checksum = %s, want file checksum", changed.Checksum)
	}
	if changed.AppliedChecksum != appliedBefore[0].Checksum {
		t.Fatalf("status[1].AppliedChecksum = %s, want %s", changed.AppliedChecksum, appliedBefore[0].Checksum)
	}
	if pending := statusFor(t, statuses, 3); pending.Applied {
		t.Fatalf("status[3] must be pending: %+v", pending)
	}

	// Возвращаем файл — Init должен применить только новую версию.
	fsys["migrations/0001_users.sql"] = &fstest.MapFile{Data: originalUsers}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init after fix: %v", err)
	}
	if n, err := d.QueryOne[int64](ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'late'`); err != nil || n != 1 {
		t.Fatalf("late table must exist after fix: n=%d err=%v", n, err)
	}
}

func TestMigrateStatus(t *testing.T) {
	d := openDB(t)
	fsys := baseMigrations()
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	// До Init таблицы учёта нет: Status не должен требовать её наличия.
	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status before init: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("status before init = %+v, want 2 files", statuses)
	}
	for _, st := range statuses {
		if st.Applied {
			t.Fatalf("nothing applied yet: %+v", st)
		}
	}

	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}

	fsys["migrations/0003_notes.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE notes (id INTEGER PRIMARY KEY);`)}
	statuses, err = m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(statuses) != 3 {
		t.Fatalf("status = %+v, want 3 entries", statuses)
	}
	if st := statusFor(t, statuses, 1); !st.Applied {
		t.Fatalf("version 1 must be applied: %+v", st)
	}
	if st := statusFor(t, statuses, 3); st.Applied {
		t.Fatalf("version 3 must be pending: %+v", st)
	}

	if err := m.Init(ctx); err != nil {
		t.Fatalf("init 3: %v", err)
	}
	statuses, err = m.Status(ctx)
	if err != nil {
		t.Fatalf("status after init: %v", err)
	}
	if len(statuses) != 3 || !statusFor(t, statuses, 3).Applied {
		t.Fatalf("status after init: %+v", statuses)
	}

	// Версия, оставшаяся в БД без файла, показывается как Missing.
	delete(fsys, "migrations/0002_posts.sql")
	statuses, err = m.Status(ctx)
	if err != nil {
		t.Fatalf("status with missing file: %v", err)
	}
	missing := statusFor(t, statuses, 2)
	if !missing.Applied || !missing.Missing {
		t.Fatalf("version 2 must be applied and missing: %+v", missing)
	}
	if missing.Checksum != missing.AppliedChecksum || missing.ChecksumMismatch {
		t.Fatalf("missing file status: %+v", missing)
	}
}

func TestMigrateEmptyDirIsNoOp(t *testing.T) {
	d := openDB(t)
	fsys := fstest.MapFS{
		"migrations/README.md":             {Data: []byte("no migrations yet")},
		"migrations/0001_ignored.down.sql": {Data: []byte("DROP TABLE nothing;")},
	}
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	if n, err := d.QueryOne[int64](ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'flecta_schema_migrations'`); err != nil || n != 0 {
		t.Fatalf("empty dir must not create the schema table: n=%d err=%v", n, err)
	}
	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(statuses) != 0 {
		t.Fatalf("status = %+v, want empty", statuses)
	}
}

func TestMigrateRollbackOnError(t *testing.T) {
	d := openDB(t)
	fsys := fstest.MapFS{
		"migrations/0001_users.sql": {Data: []byte(`CREATE TABLE users (id INTEGER PRIMARY KEY);
			INSERT INTO users(id) VALUES (1);`)},
		"migrations/0002_broken.sql": {Data: []byte(`CREATE TABLE broken (id INTEGER PRIMARY KEY);
			INSERT INTO missing_table(id) VALUES (1);`)},
	}
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err == nil {
		t.Fatal("init must fail on broken migration")
	}

	// SQLite-стратегия — один BEGIN IMMEDIATE на весь пакет: откатывается всё,
	// включая уже выполненные statement'ы первой миграции и таблицу учёта.
	for _, table := range []string{"users", "broken", "flecta_schema_migrations"} {
		n, err := d.QueryOne[int64](ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = :name`,
			db.Named{"name": table})
		if err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("table %s must be rolled back", table)
		}
	}

	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, st := range statuses {
		if st.Applied {
			t.Fatalf("nothing may be applied after rollback: %+v", st)
		}
	}

	// Исправленный пакет применяется целиком.
	fsys["migrations/0002_broken.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE broken (id INTEGER PRIMARY KEY);`)}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init after fix: %v", err)
	}
	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM users`); err != nil || n != 1 {
		t.Fatalf("users after fix: n=%d err=%v", n, err)
	}
	if n := len(migrationTitles(t, d)); n != 2 {
		t.Fatalf("applied rows = %d, want 2", n)
	}
}

func TestMigrateDuplicateVersion(t *testing.T) {
	d := openDB(t)
	fsys := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte(`SELECT 1;`)},
		"migrations/1_b.sql":    {Data: []byte(`SELECT 2;`)},
	}
	if _, err := migrate.New(fsys, "migrations", d, discardLogger()); !errors.Is(err, migrate.ErrDuplicateVersion) {
		t.Fatalf("want ErrDuplicateVersion, got %v", err)
	}
}

// TestMigrateMissingFile: удалённый файл применённой миграции — ошибка по
// умолчанию; WithAllowMissingMigrations/AllowMissingMigrations превращает её в
// предупреждение.
func TestMigrateMissingFile(t *testing.T) {
	d := openDB(t)
	fsys := baseMigrations()
	ctx := context.Background()

	m, err := migrate.New(fsys, "migrations", d, discardLogger())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}

	delete(fsys, "migrations/0002_posts.sql")
	if err := m.Init(ctx); !errors.Is(err, migrate.ErrMissingMigration) {
		t.Fatalf("want ErrMissingMigration, got %v", err)
	}

	// Status по-прежнему показывает версию как Missing, без ошибки.
	statuses, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	missing := statusFor(t, statuses, 2)
	if !missing.Applied || !missing.Missing {
		t.Fatalf("version 2 must be applied and missing: %+v", missing)
	}

	// Новый мигратор с флагом не падает.
	m2, err := migrate.New(fsys, "migrations", d, discardLogger(), migrate.WithAllowMissingMigrations())
	if err != nil {
		t.Fatalf("new with allow: %v", err)
	}
	if err := m2.Init(ctx); err != nil {
		t.Fatalf("init with AllowMissingMigrations: %v", err)
	}

	// Флаг можно выставить и на существующем миграторе.
	m.AllowMissingMigrations = true
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init after setting AllowMissingMigrations: %v", err)
	}
}

func TestMigrateLogsAppliedVersions(t *testing.T) {
	d := openDB(t)
	fsys := baseMigrations()
	ctx := context.Background()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	m, err := migrate.New(fsys, "migrations", d, logger)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := m.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}

	logged := buf.String()
	for _, want := range []string{
		"migrate: applied", "version=1", "name=users", "version=2", "name=posts",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log does not contain %q:\n%s", want, logged)
		}
	}

	buf.Reset()
	if err := m.Init(ctx); err != nil {
		t.Fatalf("second init: %v", err)
	}
	if strings.Contains(buf.String(), "migrate: applied") {
		t.Fatalf("second init must not log applied versions:\n%s", buf.String())
	}
}
