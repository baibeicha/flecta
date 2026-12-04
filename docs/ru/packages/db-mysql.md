# Пакет `mysql`

`import "github.com/baibeicha/flecta/db/mysql"`

Пакет `mysql` регистрирует драйвер MySQL (`github.com/go-sql-driver/mysql`) для `flecta/db`.

## Функции

### `Enable`

```go
func Enable()
```

Регистрирует драйвер `"mysql"` в `flecta/db` (идемпотентно через `sync.Once`).

- **Формат DSN**: стандартный для `go-sql-driver/mysql` (например, `"user:pass@tcp(host:3306)/db?parseTime=true&tls=true"`).
- **Проверка TLS**: требует `tls=true` или именованный TLS-конфиг. Значения `tls=false`, `tls=skip-verify`, `tls=preferred` или отсутствие `tls` отклоняются, если не задано `AllowInsecureDSN: true` в `db.Section` или `db.Connection`.
- **Диалект**: `db.QuestionDialect("mysql", false, true)` (плейсхолдеры `?`, savepoint'ы поддерживаются, `RETURNING` не поддерживается, `LastInsertId` поддерживается).
