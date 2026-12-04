# Package `sqlite`

`import "github.com/baibeicha/flecta/db/sqlite"`

Package `sqlite` registers the pure-Go SQLite driver (`modernc.org/sqlite`, no cgo) for `flecta/db`.

## Functions

### `Enable`

```go
func Enable()
```

Registers the `"sqlite"` driver in `flecta/db` (idempotent via `sync.Once`).

- **DSN format**: file path or `":memory:"`.
- **Dialect**: `db.QuestionDialect("sqlite", true, true)` (`?` placeholders, savepoints supported, `RETURNING` supported, `LastInsertId` supported).
