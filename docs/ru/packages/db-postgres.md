# Пакет `postgres`

`import "github.com/baibeicha/flecta/db/postgres"`

Пакет `postgres` регистрирует драйвер PostgreSQL (`github.com/jackc/pgx/v5/stdlib`) для `flecta/db`.

## Функции

### `Enable`

```go
func Enable()
```

Регистрирует драйвер `"postgres"` в `flecta/db` (идемпотентно через `sync.Once`).

- **Формат DSN**: URL (`"postgres://user:pass@host:5432/db?sslmode=verify-full"`) или libpq key=value (`"host=db user=app sslmode=require"`).
- **Проверка TLS**: требует `sslmode` со значением `verify-full`, `verify-ca` или `require`. Режимы `disable`, `allow`, `prefer` или отсутствие `sslmode` отклоняются, если не задано `AllowInsecureDSN: true` в `db.Section` или `db.Connection`.
- **Диалект**: `db.DollarDialect("postgres")` (плейсхолдеры `$n`, savepoint'ы поддерживаются, `RETURNING` поддерживается, `LastInsertId` не поддерживается).
