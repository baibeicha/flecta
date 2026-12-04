# Пакет `mongo`

`import "github.com/baibeicha/flecta/db/mongo"`

Пакет `mongo` предоставляет драйвер MongoDB для `flecta` с управлением подключением, health-check и типизированными коллекциями `Collection[T]`. В отличие от `db/sqlite`, `db/postgres` и `db/mysql`, он не использует `database/sql` и имеет собственную секцию конфигурации `flecta.mongo`.

## Константы и ошибки

- `const DefaultMaxTime = 30 * time.Second` — таймаут операций по умолчанию для `Find`, `FindOne`, `UpdateByID`, `DeleteByID` и `Count`, если `Section.MaxTime` равен нулю или отрицателен.
- `var ErrNotFound = errors.New("mongo: not found")` — возвращается `FindOne`, если документ не найден (проверять через `errors.Is`).
- `var ErrUnsafeFilter = errors.New("mongo: unsafe filter operator")` — возвращается, если фильтр или update содержит запрещённые операторы (`$where`, `$function`, `$expr`, `$accumulator`, `$map`), некорректные `$`-ключи или превышает максимальную глубину вложенности (64).

## Конфигурация

### `Section`

Секция конфига `flecta.mongo`.

| Поле | Тип | Теги / По умолчанию | Описание |
| :--- | :--- | :--- | :--- |
| `URI` | `string` | `json:"uri" validate:"required"` | URI подключения MongoDB (`mongodb://` или `mongodb+srv://`). |
| `Database` | `string` | `json:"database" validate:"required"` | Имя целевой базы данных. |
| `Timeout` | `time.Duration` | `json:"timeout" default:"10s"` | Таймаут ping при подключении (`<= 0` использует `10s`). |
| `MaxTime` | `time.Duration` | `json:"max_time" default:"30s"` | Таймаут операций по умолчанию, если у контекста нет дедлайна (`<= 0` использует `DefaultMaxTime`). |
| `AllowInsecure` | `bool` | `json:"allow_insecure"` | Разрешает подключение к не-loopback хостам без TLS (`mongodb://` без `tls=true`). Только для разработки. |

## Интеграция с DI

- `func Module() flecta.Component` — возвращает stateless-компонент, регистрирующий `Section` (`flecta.mongo`) и `*DB`.
- `func Enable()` — идемпотентно регистрирует `Module()` до вызова `flecta.ResetRegistry`.

## `DB`

`type DB struct { ... }` — клиент MongoDB и выбранная база данных.

- `func New(ctx context.Context, cfg *Section) (*DB, error)` — подключается к MongoDB, проверяет требования TLS для URI, выполняет ping и возвращает `*DB`.
- `func (d *DB) Client() *mongoDriver.Client` — возвращает базовый клиент `mongo-driver`.
- `func (d *DB) Database() *mongoDriver.Database` — возвращает выбранную базу `mongo-driver`.
- `func (d *DB) Collection[T any](name string) *Collection[T]` — возвращает типизированную коллекцию `*Collection[T]`.
- `func (d *DB) Health(ctx context.Context) error` — проверяет соединение с primary.
- `func (d *DB) Close(ctx context.Context) error` — идемпотентно отключает клиент.
- `func (d *DB) Shutdown(ctx context.Context) error` — отключает клиент при остановке DI-контейнера.

## `Collection[T]`

`type Collection[T any] struct { ... }` — типизированная коллекция MongoDB. Фильтры и update-документы проходят санитизацию перед выполнением.

### Опции `Find`

- `type FindOption func(*findOptions)` — настраивает `Find`.
- `func Limit(n int) FindOption` — ограничивает число возвращаемых документов (`0` снимает ограничение, `< 0` возвращает одним батчем).
- `func Skip(n int) FindOption` — пропускает первые `n` документов.
- `func Sort(field string, desc bool) FindOption` — задаёт сортировку по полю (`desc: true` — по убыванию). Несколько вызовов образуют составной ключ.

### Методы

- `func (c *Collection[T]) Insert(ctx context.Context, docs ...*T) error` — вставляет один или несколько документов (пустой список — no-op; `nil`-элемент — ошибка).
- `func (c *Collection[T]) Find(ctx context.Context, filter any, opts ...FindOption) ([]T, error)` — возвращает подходящие документы (`nil`-фильтр означает все документы).
- `func (c *Collection[T]) FindOne(ctx context.Context, filter any) (T, error)` — возвращает первый подходящий документ или `ErrNotFound`.
- `func (c *Collection[T]) UpdateByID(ctx context.Context, id any, update any) (int64, error)` — обновляет документ по `_id` и возвращает `ModifiedCount` (`0`, если не найден). Запрещает `$`-ключи в `id`.
- `func (c *Collection[T]) DeleteByID(ctx context.Context, id any) (int64, error)` — удаляет документ по `_id` и возвращает `DeletedCount` (`0`, если не найден). Запрещает `$`-ключи в `id`.
- `func (c *Collection[T]) Count(ctx context.Context, filter any) (int64, error)` — возвращает число документов, удовлетворяющих фильтру.
