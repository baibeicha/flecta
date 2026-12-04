# Package `mysql`

`import "github.com/baibeicha/flecta/db/mysql"`

Package `mysql` registers the MySQL driver (`github.com/go-sql-driver/mysql`) for `flecta/db`.

## Functions

### `Enable`

```go
func Enable()
```

Registers the `"mysql"` driver in `flecta/db` (idempotent via `sync.Once`).

- **DSN format**: standard `go-sql-driver/mysql` DSN (e.g. `"user:pass@tcp(host:3306)/db?parseTime=true&tls=true"`).
- **TLS validation**: requires `tls=true` or a custom TLS config name. `tls=false`, `tls=skip-verify`, `tls=preferred`, or omitted `tls` are rejected unless `AllowInsecureDSN` is `true` in `db.Section` or `db.Connection`.
- **Dialect**: `db.QuestionDialect("mysql", false, true)` (`?` placeholders, savepoints supported, `RETURNING` not supported, `LastInsertId` supported).
