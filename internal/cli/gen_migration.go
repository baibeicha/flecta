package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// defaultMigrationDir — каталог миграций по умолчанию.
	defaultMigrationDir = "migrations"
	// maxMigrationName — предельная длина имени миграции.
	maxMigrationName = 64
	// maxMigrationVersion — наибольший номер, который влезает в четыре цифры.
	maxMigrationVersion = 9999
)

// migrationVersionRe повторяет шаблон имени миграции из db/migrate:
// NNNN_name.sql. Down-файлы тоже занимают версию и учитываются при нумерации,
// иначе следующий NNNN мог бы совпасть с существующим откатом.
var migrationVersionRe = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// GenMigrationOptions — параметры команды gen migration.
type GenMigrationOptions struct {
	Name   string    // имя миграции, попадает в имя файла
	Dir    string    // каталог миграций, по умолчанию "migrations"
	Down   bool      // создать ещё и парный .down.sql
	Stdout io.Writer // куда печатать отчёт; nil — молча
}

const genMigrationUsage = `usage: flecta gen migration <name> [flags]

creates the next migration file <dir>/NNNN_<name>.sql (4-digit version, counted
from the files already in <dir>).

flags:
  --dir D   migrations directory (default "migrations")
  --down    also create <dir>/NNNN_<name>.down.sql for the same version
  -h, --help
`

// runGenMigration разбирает аргументы и создаёт файл миграции.
func runGenMigration(args []string, stdout, stderr io.Writer) int {
	opts := GenMigrationOptions{Dir: defaultMigrationDir}
	pos, help, err := parseFlags(args, flagSet{
		bools:   map[string]*bool{"down": &opts.Down},
		strings: map[string]*string{"dir": &opts.Dir},
	})
	if help {
		fmt.Fprint(stdout, genMigrationUsage)
		return exitOK
	}
	if err != nil {
		return genUsageError(stderr, "gen migration", err, genMigrationUsage)
	}
	name, err := onePositional(pos, "migration name")
	if err != nil {
		return genUsageError(stderr, "gen migration", err, genMigrationUsage)
	}

	opts.Name = name
	opts.Stdout = stdout
	if err := GenMigration(opts); err != nil {
		fmt.Fprintf(stderr, "flecta gen migration: %v\n", err)
		return exitError
	}
	return exitOK
}

// GenMigration создаёт следующую по номеру миграцию и, при Down, её откат.
// Существующие файлы не перезаписываются: имя выбирается по максимальному
// занятому номеру, а запись идёт с O_EXCL.
func GenMigration(o GenMigrationOptions) error {
	name := strings.TrimSpace(o.Name)
	if err := validateMigrationName(name); err != nil {
		return err
	}

	dir := strings.TrimSpace(o.Dir)
	if dir == "" {
		dir = defaultMigrationDir
	}
	version, err := nextMigrationVersion(dir)
	if err != nil {
		return err
	}
	if version > maxMigrationVersion {
		return fmt.Errorf("%s: next migration version %d does not fit four digits", dir, version)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	created := make([]string, 0, 2)
	downs := []bool{false}
	if o.Down {
		downs = append(downs, true)
	}
	for _, down := range downs {
		path := filepath.Join(dir, migrationFileName(version, name, down))
		if err := writeExclusive(path, migrationTemplate(version, name, down)); err != nil {
			return err
		}
		created = append(created, path)
	}

	if o.Stdout != nil {
		for _, path := range created {
			fmt.Fprintf(o.Stdout, "created %s\n", path)
		}
	}
	return nil
}

// migrationFileName собирает имя файла миграции: NNNN_name.sql или
// NNNN_name.down.sql.
func migrationFileName(version int, name string, down bool) string {
	if down {
		return fmt.Sprintf("%04d_%s.down.sql", version, name)
	}
	return fmt.Sprintf("%04d_%s.sql", version, name)
}

// migrationTemplate собирает пустой шаблон миграции с комментарием.
func migrationTemplate(version int, name string, down bool) string {
	file := migrationFileName(version, name, down)
	if down {
		up := migrationFileName(version, name, false)
		return fmt.Sprintf("-- %s — откат миграции %s.\n--\n-- Верните схему к состоянию до %s.\n", file, up, up)
	}
	return fmt.Sprintf("-- %s — миграция вперёд.\n--\n-- Опишите изменение схемы ниже. Применённый файл менять нельзя: мигратор\n-- сверяет sha256 содержимого (flecta_schema_migrations.checksum).\n", file)
}

// validateMigrationName проверяет имя миграции. Оно становится частью имени
// файла, поэтому точки, слэши и пробелы запрещены: "name.down" превратилось бы
// в down-файл и было бы проигнорировано мигратором.
func validateMigrationName(name string) error {
	switch {
	case name == "":
		return errors.New("migration name must not be empty")
	case len(name) > maxMigrationName:
		return fmt.Errorf("migration name %q is longer than %d characters", name, maxMigrationName)
	}
	for _, r := range name {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		case r == '_' || r == '-':
		default:
			return fmt.Errorf("invalid migration name %q: use letters, digits, '_' or '-'", name)
		}
	}
	return nil
}

// nextMigrationVersion возвращает следующий номер по существующим файлам:
// максимум занятых версий плюс один; пустой или отсутствующий каталог — 1.
func nextMigrationVersion(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("inspect %s: %w", dir, err)
	}

	maxVersion := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationVersionRe.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		if version > maxVersion {
			maxVersion = version
		}
	}
	return maxVersion + 1, nil
}

// writeExclusive создаёт файл и никогда не перезаписывает существующий.
func writeExclusive(path, body string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s already exists", path)
		}
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
