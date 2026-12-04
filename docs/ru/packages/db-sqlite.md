# Пакет `sqlite`

`import "github.com/baibeicha/flecta/db/sqlite"`

Пакет `sqlite` регистрирует pure-Go драйвер SQLite (`modernc.org/sqlite`, без cgo) для `flecta/db`.

## Функции

### `Enable`

```go
func Enable()
```

Регистрирует драйвер `"sqlite"` в `flecta/db` (идемпотентно через `sync.Once`).

- **Формат DSN**: путь к файлу или `":memory:"`.
- **Диалект**: `db.QuestionDialect("sqlite", true, true)` (плейсхолдеры `?`, savepoint'ы поддерживаются, `RETURNING` поддерживается, `LastInsertId` поддерживается).
