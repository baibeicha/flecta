# Пакет `apikey`

Путь импорта: `github.com/baibeicha/flecta/auth/apikey`

Аутентификация по API-ключам для `flecta/web`. Ключи имеют формат `flk_<id>_<secret>`, где `id` — случайный 16-байтный hex-идентификатор, а `secret` — 32 случайных байта в base64url без padding. В хранилище сохраняется только SHA-256 хэш секрета в hex; открытый секрет возвращается один раз в `Issue`.

Middleware заполняет scoped-авторизацию `flecta/auth` (`auth.Set`) с приоритетом `6` (до middleware `auth`), поэтому ключи работают совместно с правилами `auth` и гейтами `web` (`HasRole`, `HasScope`).

## Переменные

- `ErrNotFound`: Возвращается `Store`, если ключ с указанным `id` не найден.
- `ErrExists`: Возвращается `Store` при попытке создать ключ с уже существующим `id`.

## Интерфейсы

### `Store`

Потокобезопасное хранилище API-ключей.

```go
type Store interface {
    Create(ctx context.Context, k *Key, secret string) error
    GetByID(ctx context.Context, id string) (*Key, error)
    Revoke(ctx context.Context, id string) error
    List(ctx context.Context) ([]*Key, error)
}
```

- `Create(ctx context.Context, k *Key, secret string) error`: Сохраняет новый ключ. Драйвер может вычислить или проверить хэш по `secret`, но обязан сохранять только `Key.Hash` и никогда — открытый секрет.
- `GetByID(ctx context.Context, id string) (*Key, error)`: Возвращает ключ по `id` или `ErrNotFound`.
- `Revoke(ctx context.Context, id string) error`: Помечает ключ как отозванный или возвращает `ErrNotFound`.
- `List(ctx context.Context) ([]*Key, error)`: Возвращает все сохранённые ключи.

## Структуры

### `Key`

Метаданные сохранённого API-ключа.

```go
type Key struct {
    ID        string
    Name      string
    Hash      string // sha256(secret), hex
    Roles     []string
    Scopes    []string
    ExpiresAt time.Time
    CreatedAt time.Time
    Revoked   bool
}
```

- `ID`: Случайный 128-битный hex-идентификатор.
- `Name`: Читаемое имя ключа.
- `Hash`: SHA-256 хэш секрета в нижнем регистре hex.
- `Roles`: Роли, назначаемые principal.
- `Scopes`: Права (scopes), назначаемые principal.
- `ExpiresAt`: Срок действия; нулевое значение означает бессрочный ключ.
- `CreatedAt`: Время создания.
- `Revoked`: Флаг отзыва ключа.

### `Section`

Секция конфигурации `flecta.apikey`.

```go
type Section struct {
    Header string `json:"header" default:"X-API-Key"`
}
```

- `Header`: Имя HTTP-заголовка, из которого читается ключ (по умолчанию `"X-API-Key"`).

### `Authenticator`

Выдаёт и проверяет API-ключи. Реализует `web.MiddlewareProvider`.

#### Функции

- `New(store Store, cfg *Section) (*Authenticator, error)`: Создаёт `Authenticator`. `store` обязателен. Если `cfg` равен `nil` или `Header` пуст, используется `"X-API-Key"`. Проверяет, что `Header` является корректным HTTP-токеном.

#### Методы `Authenticator`

- `Issue(ctx context.Context, name string, roles, scopes []string, ttl time.Duration) (id, secret string, err error)`: Генерирует новый ключ, сохраняет его хэш и возвращает `id` и `secret`. `ttl == 0` создаёт бессрочный ключ; отрицательный `ttl` возвращает ошибку.
- `MiddlewarePriority() int`: Возвращает `6`, чтобы middleware выполнялся до `auth`.
- `Middleware() web.Middleware`: Читает ключ из `Section.Header`. Пустой заголовок пропускает запрос дальше. Невалидный, неизвестный, отозванный или истёкший ключ отклоняется с `401 Unauthorized` (`"invalid api key"`). Валидный ключ устанавливает `auth.Principal` с субъектом `"apikey:" + id`, ролями, правами и сроком действия ключа.

### `MemoryStore`

Потокобезопасная in-memory реализация `Store`.

#### Функции

- `NewMemoryStore() Store`: Создаёт пустое хранилище `MemoryStore`.

#### Методы `MemoryStore`

- `Create(ctx context.Context, k *Key, secret string) error`: Сохраняет копию `k`, вычисляя `Hash` из `secret`, если `k.Hash` пуст. Возвращает `ErrExists`, если `id` уже существует.
- `GetByID(ctx context.Context, id string) (*Key, error)`: Возвращает копию ключа или `ErrNotFound`.
- `Revoke(ctx context.Context, id string) error`: Помечает ключ отозванным (идемпотентно) или возвращает `ErrNotFound`.
- `List(ctx context.Context) ([]*Key, error)`: Возвращает копии всех ключей, отсортированные по `CreatedAt`, затем по `ID`.

## Функции

### `Module`

```go
func Module() flecta.Component
```

Возвращает stateless-компонент `flecta.Component`, объединяющий `Section` (`flecta.Path("apikey")`), `NewMemoryStore` и `New`.

### `Enable`

```go
func Enable()
```

Регистрирует `Module()` однократно через `flecta.UseOnce`.
