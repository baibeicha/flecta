# Package `migrate`

`import "github.com/baibeicha/flecta/db/migrate"`

Package `migrate` provides forward-only SQL migrations on top of `flecta/db`.

Migrations are `NNNN_name.sql` files in a directory inside an `fs.FS` (typically `embed.FS`). `NNNN_name.down.sql` files and non-matching files are ignored. State is stored in `flecta_schema_migrations` with a SHA-256 hex checksum of each file. `Init` acquires a database lock (session advisory lock in PostgreSQL, `BEGIN IMMEDIATE` transaction in SQLite).

## Errors

- `var ErrDuplicateVersion = errors.New("duplicate migration version")` — two migration files share the same version number.
- `var ErrChecksumMismatch = errors.New("checksum mismatch")` — an already-applied migration file's content has changed.
- `var ErrMissingMigration = errors.New("applied migration has no file")` — a version is recorded in the database, but its file is missing (unless `WithAllowMissingMigrations` is set).
- `var ErrUnknownDialect = errors.New("unsupported dialect")` — database dialect is not `"postgres"` or `"sqlite"`.

## Types

### `Option`

```go
type Option func(*Migrator)
```

Configures a `Migrator` during creation.

- `func WithAllowMissingMigrations() Option` — allows `Init` to succeed when files for already-applied migrations are missing.

### `Status`

Represents the state of a single migration version.

| Field | Type | Description |
| :--- | :--- | :--- |
| `Version` | `int64` | Migration version number. |
| `Name` | `string` | Migration name. |
| `Applied` | `bool` | Whether the version is recorded in `flecta_schema_migrations`. |
| `Checksum` | `string` | SHA-256 hex checksum of the file (or DB checksum if `Missing` is true). |
| `AppliedChecksum` | `string` | Checksum recorded in the DB (populated on mismatch or missing file). |
| `ChecksumMismatch` | `bool` | `true` if the file content changed after being applied. |
| `Missing` | `bool` | `true` if the version is in the DB but the file is missing. |

### `Migrator`

Applies SQL migrations from `fs.FS` to a `*db.DB`.

| Field | Type | Description |
| :--- | :--- | :--- |
| `AllowMissingMigrations` | `bool` | Allows `Init` when files for applied migrations are missing (default `false`). |

#### Constructors and DI

- `func New(fsys fs.FS, dir string, d *db.DB, log *slog.Logger, opts ...Option) (*Migrator, error)` — creates a `Migrator`, reads `dir`, and validates filenames and duplicate versions without applying anything.
- `func Module(fsys fs.FS, dir string) flecta.Component` — returns a stateless component providing `*Migrator`.
- `func Enable(fsys fs.FS, dir string)` — registers `*Migrator` in the `flecta` container graph (`db.Enable` and a driver must be registered before it).

#### Methods

- `func (m *Migrator) Init(ctx context.Context) error` — applies pending migrations under a lock. Verifies checksums of all applied migrations before applying new ones.
- `func (m *Migrator) Status(ctx context.Context) ([]Status, error)` — compares migration files with database records without failing on checksum mismatches or missing files.
