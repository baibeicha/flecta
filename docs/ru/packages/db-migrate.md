# Пакет `migrate`

`import "github.com/baibeicha/flecta/db/migrate"`

Пакет `migrate` реализует SQL-миграции (только вперёд) поверх `flecta/db`.

Миграции — это файлы `NNNN_name.sql` в каталоге внутри `fs.FS` (обычно `embed.FS`). Файлы `NNNN_name.down.sql` и файлы, не подходящие под шаблон, игнорируются. Состояние хранится в таблице `flecta_schema_migrations` с SHA-256 (hex) контрольной суммой каждого файла. `Init` захватывает блокировку (сессионную advisory-блокировку в PostgreSQL, транзакцию `BEGIN IMMEDIATE` в SQLite).

## Ошибки

- `var ErrDuplicateVersion = errors.New("duplicate migration version")` — две миграции имеют одинаковую версию.
- `var ErrChecksumMismatch = errors.New("checksum mismatch")` — содержимое уже применённой миграции изменилось.
- `var ErrMissingMigration = errors.New("applied migration has no file")` — версия применена в БД, но файл миграции отсутствует (если не задана опция `WithAllowMissingMigrations`).
- `var ErrUnknownDialect = errors.New("unsupported dialect")` — диалект базы данных не `"postgres"` и не `"sqlite"`.

## Типы

### `Option`

```go
type Option func(*Migrator)
```

Настраивает `Migrator` при создании.

- `func WithAllowMissingMigrations() Option` — разрешает `Init` при отсутствующих файлах уже применённых миграций.

### `Status`

Состояние одной версии миграции.

| Поле | Тип | Описание |
| :--- | :--- | :--- |
| `Version` | `int64` | Номер версии миграции. |
| `Name` | `string` | Имя миграции. |
| `Applied` | `bool` | Применена ли версия в `flecta_schema_migrations`. |
| `Checksum` | `string` | SHA-256 (hex) содержимого файла (или сумма из БД, если `Missing == true`). |
| `AppliedChecksum` | `string` | Контрольная сумма из БД (заполняется при расхождении или отсутствии файла). |
| `ChecksumMismatch` | `bool` | `true`, если файл изменён после применения. |
| `Missing` | `bool` | `true`, если версия есть в БД, но файл отсутствует. |

### `Migrator`

Применяет SQL-миграции из `fs.FS` к `*db.DB`.

| Поле | Тип | Описание |
| :--- | :--- | :--- |
| `AllowMissingMigrations` | `bool` | Разрешает `Init` при отсутствии файлов уже применённых миграций (по умолчанию `false`). |

#### Конструкторы и DI

- `func New(fsys fs.FS, dir string, d *db.DB, log *slog.Logger, opts ...Option) (*Migrator, error)` — создаёт `Migrator`, читает `dir` и проверяет имена и дубликаты версий без применения миграций.
- `func Module(fsys fs.FS, dir string) flecta.Component` — возвращает stateless-компонент для `*Migrator`.
- `func Enable(fsys fs.FS, dir string)` — регистрирует `*Migrator` в графе `flecta` (`db.Enable` и драйвер должны быть зарегистрированы ранее).

#### Методы

- `func (m *Migrator) Init(ctx context.Context) error` — применяет неприменённые миграции под блокировкой. Всегда проверяет контрольные суммы уже применённых версий.
- `func (m *Migrator) Status(ctx context.Context) ([]Status, error)` — сопоставляет файлы миграций с записями в БД без ошибки при расхождении контрольных сумм или отсутствии файлов.
