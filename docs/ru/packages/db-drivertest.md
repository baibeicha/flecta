# Пакет `drivertest`

`import "github.com/baibeicha/flecta/db/drivertest"`

Пакет `drivertest` предоставляет контрактные проверки SQL-драйверов для `flecta/db`. Проверяет базовое поведение `*db.DB`, не зависящее от конкретной СУБД: `Named` CRUD, `Query`/`QueryOne`, commit/rollback транзакций, savepoint'ы (если поддерживаются диалектом), маппинг `NULL`/`*string` и `time.Time`.

## Функции

### `Run`

```go
func Run(t *testing.T, d *db.DB)
```

Выполняет набор контрактных проверок на соединении `d`.

- Создаёт уникальную временную таблицу на основе `t.Name()` и удаляет её в `t.Cleanup`.
- Безопасна для повторного запуска на одном и том же `*db.DB`.
- Запускает подтесты: `NamedCRUD`, `Tx` и `Savepoints`.
