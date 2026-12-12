# inbox

Пакет `inbox` (`github.com/baibeicha/flecta/inbox`) обеспечивает идемпотентную обработку входящих сообщений поверх `flecta/db`.

Ключ сообщения записывается в таблицу в той же транзакции БД, что и бизнес-логика. Повторная доставка упирается в `PRIMARY KEY`, откатывает транзакцию и возвращает `(false, nil)`. Если обработчик возвращает ошибку, запись ключа также откатывается, позволяя обработать сообщение повторно.

## Константы

- `DefaultTable = "flecta_inbox"` — имя таблицы дедупликации по умолчанию.

## Функции

- `func CreateTableSQL(table string) string` — возвращает SQL `CREATE TABLE IF NOT EXISTS` для таблицы идемпотентности (совместим с PostgreSQL и SQLite; при пустом или некорректном имени используется `DefaultTable`).

## Типы

### Inbox

- `type Inbox struct` — дедупликатор входящих сообщений по ключу.
- `func New(d *db.DB, table string, log *slog.Logger) (*Inbox, error)` — создаёт `Inbox`. Пустое значение `table` заменяется на `DefaultTable`; имя таблицы проверяется по строгому шаблону для защиты от SQL-инъекций.
- `func (i *Inbox) Handle(ctx context.Context, key string, fn func(context.Context, *db.Tx) error) (bool, error)` — выполняет `fn` не более одного раза для ключа `key`:
  - `(true, nil)` — `fn` выполнен и транзакция закоммичена;
  - `(false, nil)` — ключ уже был обработан (дубликат);
  - `(false, err)` — ошибка вставки ключа или `fn`; транзакция откатывается целиком.
- `func (i *Inbox) Handled(ctx context.Context, key string) (bool, error)` — сообщает, был ли уже обработан ключ `key`.
- `func (i *Inbox) EnsureTable(ctx context.Context) error` — создаёт таблицу ключей с помощью `CreateTableSQL`.
- `func (i *Inbox) Migrate(ctx context.Context) error` — создаёт таблицу ключей для текущего SQL-диалекта.
- `func (i *Inbox) Table() string` — возвращает имя таблицы ключей.
