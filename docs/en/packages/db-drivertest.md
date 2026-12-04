# Package `drivertest`

`import "github.com/baibeicha/flecta/db/drivertest"`

Package `drivertest` provides contract tests for `flecta/db` SQL drivers. It verifies database-agnostic `*db.DB` behavior: `Named` CRUD, `Query`/`QueryOne`, transaction commit/rollback, savepoints (if supported by the dialect), `NULL`/`*string` mapping, and `time.Time`.

## Functions

### `Run`

```go
func Run(t *testing.T, d *db.DB)
```

Runs the contract test suite against connection `d`.

- Creates a unique temporary table named from `t.Name()` and drops it in `t.Cleanup`.
- Safe to run multiple times on the same `*db.DB`.
- Executes subtests: `NamedCRUD`, `Tx`, and `Savepoints`.
