# inbox

Package `inbox` (`github.com/baibeicha/flecta/inbox`) provides idempotent processing of incoming messages on top of `flecta/db`.

The message key is inserted into the inbox table within the same database transaction as the business logic. Duplicate deliveries hit the `PRIMARY KEY` constraint, roll back the transaction, and return `(false, nil)`. If the handler returns an error, the key insertion is rolled back so the message can be retried.

## Constants

- `DefaultTable = "flecta_inbox"` — default deduplication table name.

## Functions

- `func CreateTableSQL(table string) string` — returns `CREATE TABLE IF NOT EXISTS` SQL for the idempotency table (compatible with PostgreSQL and SQLite; falls back to `DefaultTable` if `table` is empty or invalid).

## Types

### Inbox

- `type Inbox struct` — key-based incoming message deduplicator.
- `func New(d *db.DB, table string, log *slog.Logger) (*Inbox, error)` — creates an `Inbox`. An empty `table` defaults to `DefaultTable`; the table name is validated against a strict pattern to prevent SQL injection.
- `func (i *Inbox) Handle(ctx context.Context, key string, fn func(context.Context, *db.Tx) error) (bool, error)` — executes `fn` at most once for `key`:
  - `(true, nil)` — `fn` executed and transaction committed;
  - `(false, nil)` — `key` was already processed (duplicate);
  - `(false, err)` — key insertion or `fn` failed; the transaction is rolled back.
- `func (i *Inbox) Handled(ctx context.Context, key string) (bool, error)` — reports whether `key` has already been processed.
- `func (i *Inbox) EnsureTable(ctx context.Context) error` — creates the inbox table using `CreateTableSQL`.
- `func (i *Inbox) Migrate(ctx context.Context) error` — creates the inbox table for the current SQL dialect.
- `func (i *Inbox) Table() string` — returns the inbox table name.
