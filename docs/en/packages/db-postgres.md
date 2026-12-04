# Package `postgres`

`import "github.com/baibeicha/flecta/db/postgres"`

Package `postgres` registers the PostgreSQL driver (`github.com/jackc/pgx/v5/stdlib`) for `flecta/db`.

## Functions

### `Enable`

```go
func Enable()
```

Registers the `"postgres"` driver in `flecta/db` (idempotent via `sync.Once`).

- **DSN format**: URL (`"postgres://user:pass@host:5432/db?sslmode=verify-full"`) or libpq key=value (`"host=db user=app sslmode=require"`).
- **TLS validation**: requires `sslmode` to be `verify-full`, `verify-ca`, or `require`. `disable`, `allow`, `prefer`, or omitted `sslmode` are rejected unless `AllowInsecureDSN` is `true` in `db.Section` or `db.Connection`.
- **Dialect**: `db.DollarDialect("postgres")` (`$n` placeholders, savepoints supported, `RETURNING` supported, `LastInsertId` not supported).
