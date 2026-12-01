// Package migrate — SQL-миграции поверх flecta/db.
//
// Миграции — файлы NNNN_name.sql в каталоге dir внутри fs.FS (обычно
// embed.FS). NNNN — версия (int64), name — произвольное имя. Файлы
// NNNN_name.down.sql не применяются и игнорируются: пакет накатывает схему
// только вперёд. Дубликаты версий — ошибка; файлы, не подходящие под шаблон,
// молча пропускаются. Пустой каталог — no-op.
//
// Состояние хранится в таблице flecta_schema_migrations, которая создаётся до
// применения миграций. Для каждой применённой версии записывается sha256
// содержимого файла (hex); при следующем запуске checksum сверяется, и
// расхождение прерывает Init до применения новых версий.
//
// Init захватывает блокировку на всё время применения: в PostgreSQL — сессионную
// advisory-блокировку на выделенном *sql.Conn, в SQLite — транзакцию
// BEGIN IMMEDIATE на выделенном *sql.Conn. Неизвестный диалект — ошибка.
package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/db"
)

// tableName — таблица учёта применённых миграций.
const tableName = "flecta_schema_migrations"

const createTableSQL = `CREATE TABLE IF NOT EXISTS flecta_schema_migrations (
	version BIGINT PRIMARY KEY,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at TIMESTAMP NOT NULL
)`

var (
	// ErrDuplicateVersion — две миграции с одной версией.
	ErrDuplicateVersion = errors.New("duplicate migration version")
	// ErrChecksumMismatch — содержимое применённой миграции изменилось.
	ErrChecksumMismatch = errors.New("checksum mismatch")
	// ErrMissingMigration — версия применена в БД, но файла миграции больше
	// нет. По умолчанию это ошибка Init: иначе схема незаметно «дрейфует».
	ErrMissingMigration = errors.New("applied migration has no file")
	// ErrUnknownDialect — диалект базы не поддерживает блокировки пакета.
	ErrUnknownDialect = errors.New("unsupported dialect")
)

// Option настраивает мигратор при создании.
type Option func(*Migrator)

// WithAllowMissingMigrations разрешает Init при отсутствующих файлах уже
// применённых миграций (по умолчанию это ошибка ErrMissingMigration).
func WithAllowMissingMigrations() Option {
	return func(m *Migrator) { m.AllowMissingMigrations = true }
}

// migrationNameRe — шаблон имени миграции: NNNN_name.sql.
var migrationNameRe = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// Status — состояние одной версии миграции.
//
// Checksum — sha256 содержимого файла в hex. Для применённой версии, файл
// которой отсутствует, — checksum, записанный в БД.
//
// Остальные поля диагностические и заполняются только при расхождении, чтобы
// успешный Status оставался компактным:
//
//   - AppliedChecksum — checksum из БД, если файл изменён или отсутствует;
//   - ChecksumMismatch — файл изменён после применения;
//   - Missing — версия есть в БД, но файла в каталоге нет.
type Status struct {
	Version  int64
	Name     string
	Applied  bool
	Checksum string

	AppliedChecksum  string
	ChecksumMismatch bool
	Missing          bool
}

// migration — разобранная миграция.
type migration struct {
	version  int64
	name     string
	path     string
	checksum string
	sql      string
}

// Migrator применяет SQL-миграции из fs.FS к базе flecta/db.
type Migrator struct {
	fsys fs.FS
	dir  string
	db   *db.DB
	log  *slog.Logger

	dialect   db.Dialect
	insertSQL string

	// AllowMissingMigrations разрешает Init, когда для применённой версии
	// нет файла миграции. По умолчанию false: удалённый файл — ошибка
	// ErrMissingMigration.
	AllowMissingMigrations bool

	mu sync.Mutex
}

// New создаёт мигратор. fsys — файловая система с каталогом dir ("." — корень),
// d — открытая база, log — логгер (nil — slog.Default()).
//
// New читает каталог и проверяет имена и дубликаты версий, но ничего не
// применяет. Каталог должен существовать; пустой каталог допустим.
// WithAllowMissingMigrations() разрешает отсутствие файлов применённых
// миграций (см. Migrator.AllowMissingMigrations).
func New(fsys fs.FS, dir string, d *db.DB, log *slog.Logger, opts ...Option) (*Migrator, error) {
	if fsys == nil {
		return nil, errors.New("migrate: nil fs.FS")
	}
	if d == nil {
		return nil, errors.New("migrate: nil db")
	}
	dialect := d.Dialect()
	if dialect == nil {
		return nil, errors.New("migrate: database has no dialect")
	}
	switch dialect.Name() {
	case dialectPostgres, dialectSQLite:
	default:
		return nil, fmt.Errorf("migrate: new: %w: %q", ErrUnknownDialect, dialect.Name())
	}
	if dir == "" {
		dir = "."
	} else {
		dir = path.Clean(dir)
	}
	if log == nil {
		log = slog.Default()
	}

	m := &Migrator{
		fsys:      fsys,
		dir:       dir,
		db:        d,
		log:       log,
		dialect:   dialect,
		insertSQL: insertStatement(dialect),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if _, err := m.load(); err != nil {
		return nil, fmt.Errorf("migrate: new: %w", err)
	}
	return m, nil
}

// Module возвращает stateless-бандл *Migrator для передачи в flecta.New.
func Module(fsys fs.FS, dir string) flecta.Component {
	return flecta.Of(func(d *db.DB, log *slog.Logger) (*Migrator, error) {
		return New(fsys, dir, d, log)
	})
}

// Enable регистрирует *Migrator в графе flecta. Init мигратора вызывается
// контейнером при Build; flecta/db должен быть зарегистрирован раньше
// (db.Enable + драйвер, например db/sqlite).
//
// Enable следует вызывать один раз: повторная регистрация даст дубль
// компонента *Migrator.
func Enable(fsys fs.FS, dir string) {
	flecta.Use(Module(fsys, dir))
}

// Init применяет ещё не применённые миграции. Повторный вызов — no-op.
// Checksum уже применённых версий проверяется всегда, даже если новых
// миграций нет: расхождение — ошибка, и ни одна новая версия не применяется.
func (m *Migrator) Init(ctx context.Context) error {
	if m == nil {
		return errors.New("migrate: nil Migrator")
	}
	files, err := m.load()
	if err != nil {
		return fmt.Errorf("migrate: init: %w", err)
	}
	if len(files) == 0 {
		m.log.DebugContext(ctx, "migrate: no migration files", "dir", m.dir)
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.apply(ctx, files); err != nil {
		return fmt.Errorf("migrate: init: %w", err)
	}
	return nil
}

// Status сопоставляет файлы миграций с записями в БД. Отсутствие таблицы
// учёта не считается ошибкой: все файлы тогда возвращаются как неприменённые.
//
// Status не падает при расхождении checksum: расхождение видно по полям
// ChecksumMismatch/AppliedChecksum, а также для версий, оставшихся в БД без
// файла (Missing). Ошибку расхождения возвращает только Init.
func (m *Migrator) Status(ctx context.Context) ([]Status, error) {
	if m == nil {
		return nil, errors.New("migrate: nil Migrator")
	}
	files, err := m.load()
	if err != nil {
		return nil, fmt.Errorf("migrate: status: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	conn, err := m.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("migrate: status: acquire connection: %w", err)
	}
	defer conn.Close()

	applied := map[int64]appliedRecord{}
	exists, err := m.tableExists(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("migrate: status: %w", err)
	}
	if exists {
		applied, err = m.readApplied(ctx, conn)
		if err != nil {
			return nil, fmt.Errorf("migrate: status: %w", err)
		}
	}
	return buildStatus(files, applied), nil
}

// load читает каталог, отбирает миграции и проверяет версии.
func (m *Migrator) load() ([]migration, error) {
	entries, err := fs.ReadDir(m.fsys, m.dir)
	if err != nil {
		return nil, fmt.Errorf("read dir %q: %w", m.dir, err)
	}

	out := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version, name, ok, err := matchMigrationName(entry.Name())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		file := path.Join(m.dir, entry.Name())
		body, err := fs.ReadFile(m.fsys, file)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", file, err)
		}
		out = append(out, migration{
			version:  version,
			name:     name,
			path:     file,
			checksum: checksum(body),
			sql:      string(body),
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := 1; i < len(out); i++ {
		if out[i].version != out[i-1].version {
			continue
		}
		return nil, fmt.Errorf("%w: version %d in %q and %q",
			ErrDuplicateVersion, out[i].version, out[i-1].path, out[i].path)
	}
	return out, nil
}

// matchMigrationName разбирает имя файла. ok=false — файл не миграция
// (down-файлы и произвольные имена игнорируются).
func matchMigrationName(filename string) (version int64, name string, ok bool, err error) {
	if strings.HasSuffix(filename, ".down.sql") {
		return 0, "", false, nil
	}
	match := migrationNameRe.FindStringSubmatch(filename)
	if match == nil {
		return 0, "", false, nil
	}
	version, err = strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return 0, "", false, fmt.Errorf("file %q: invalid version: %w", filename, err)
	}
	return version, match[2], true, nil
}

// checksum возвращает sha256 содержимого в hex.
func checksum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// buildStatus объединяет файлы и записи БД в отсортированный список.
func buildStatus(files []migration, applied map[int64]appliedRecord) []Status {
	out := make([]Status, 0, len(files)+len(applied))
	seen := make(map[int64]bool, len(files))
	for _, file := range files {
		st := Status{Version: file.version, Name: file.name, Checksum: file.checksum}
		if rec, ok := applied[file.version]; ok {
			st.Applied = true
			if rec.checksum != file.checksum {
				st.AppliedChecksum = rec.checksum
				st.ChecksumMismatch = true
			}
		}
		out = append(out, st)
		seen[file.version] = true
	}

	missing := make([]int64, 0, len(applied))
	for version := range applied {
		if !seen[version] {
			missing = append(missing, version)
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	for _, version := range missing {
		rec := applied[version]
		out = append(out, Status{
			Version:         version,
			Name:            rec.name,
			Applied:         true,
			Checksum:        rec.checksum,
			AppliedChecksum: rec.checksum,
			Missing:         true,
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out
}

// logApplied пишет Info о применённой версии.
func (m *Migrator) logApplied(ctx context.Context, mg migration, dur time.Duration) {
	m.logger().InfoContext(ctx, "migrate: applied",
		"version", mg.version,
		"name", mg.name,
		"dur", dur,
	)
}

// warn пишет предупреждение; Migrator, собранный в тестах вручную, может не
// иметь логгера.
func (m *Migrator) warn(ctx context.Context, msg string, args ...any) {
	m.logger().WarnContext(ctx, msg, args...)
}

func (m *Migrator) logger() *slog.Logger {
	if m.log != nil {
		return m.log
	}
	return slog.Default()
}
