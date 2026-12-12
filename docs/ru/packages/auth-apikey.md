# Пакет `apikey`

Путь импорта: `github.com/baibeicha/flecta/auth/apikey`

Аутентификация по API-ключам для `flecta/web`. Ключи поддерживают форматы `flk_<id>_<secret>` (где `id` — случайный 16-байтный hex-идентификатор) и `flk__<id>.<secret>`, где `secret` — 32 случайных байта в base64url без padding. В хранилище сохраняется только SHA-256 хэш секрета в hex (или `hmac256:<hex>` HMAC-SHA256, если задан `Section.Pepper`); открытый секрет возвращается один раз в `Issue` / `IssueForTenant`.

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
    ID         string
    TenantID   string
    Prefix     string
    Name       string
    Hash       string // sha256(secret), hex или hmac256:<hex>
    Roles      []string
    Scopes     []string
    ExpiresAt  time.Time
    CreatedAt  time.Time
    LastUsedAt time.Time
    Revoked    bool
    Metadata   map[string]string
}
```

- `ID`: Случайный 128-битный hex-идентификатор.
- `TenantID`: Необязательный идентификатор тенанта (передаётся в `Principal.Extra["tenant_id"]`).
- `Prefix`: Необязательный префикс ключа (передаётся в `Principal.Extra["key_prefix"]`).
- `Name`: Читаемое имя ключа.
- `Hash`: SHA-256 хэш секрета в нижнем регистре hex (или `hmac256:<hex>` при заданном `Pepper`).
- `Roles`: Роли, назначаемые principal.
- `Scopes`: Права (scopes), назначаемые principal.
- `ExpiresAt`: Срок действия; нулевое значение означает бессрочный ключ.
- `CreatedAt`: Время создания.
- `LastUsedAt`: Время последнего использования ключа.
- `Revoked`: Флаг отзыва ключа.
- `Metadata`: Произвольные метаданные ключа.

### `IssueRequest`

Параметры выпуска API-ключа для тенанта через `Authenticator.IssueForTenant`.

```go
type IssueRequest struct {
    TenantID string
    Name     string
    Prefix   string
    Roles    []string
    Scopes   []string
    Metadata map[string]string
    TTL      time.Duration
}
```

### `Section`

Секция конфигурации `flecta.apikey`.

```go
type Section struct {
    Header string        `json:"header" default:"X-API-Key"`
    Pepper config.Secret `json:"pepper"`
}
```

- `Header`: Имя HTTP-заголовка, из которого читается ключ (по умолчанию `"X-API-Key"`).
- `Pepper`: Необязательный секрет для HMAC-SHA256 хэширования ключей (`hmac256:<hex>`). При проверке поддерживается откат к обычному SHA-256 для legacy-ключей.

### `Authenticator`

Выдаёт и проверяет API-ключи. Реализует `web.MiddlewareProvider`.

#### Функции

- `New(store Store, cfg *Section) (*Authenticator, error)`: Создаёт `Authenticator`. `store` обязателен. Если `cfg` равен `nil` или `Header` пуст, используется `"X-API-Key"`. Проверяет, что `Header` является корректным HTTP-токеном.

#### Методы `Authenticator`

- `Header() string`: Возвращает настроенное имя HTTP-заголовка для API-ключа (по умолчанию `"X-API-Key"`).
- `Verify(ctx context.Context, raw string) (*auth.Principal, error)`: Проверяет сырой API-ключ (`flk_<id>_<secret>` или `flk__<id>.<secret>`) и возвращает `*auth.Principal`, не требуя активного `web.Scope` в `ctx`.
- `Issue(ctx context.Context, name string, roles, scopes []string, ttl time.Duration) (id, secret string, err error)`: Генерирует новый ключ, сохраняет его хэш и возвращает `id` и `secret`. `ttl == 0` создаёт бессрочный ключ; отрицательный `ttl` возвращает ошибку.
- `IssueForTenant(ctx context.Context, req IssueRequest) (id, secret string, err error)`: Генерирует ключ с расширенными атрибутами (`TenantID`, `Prefix`, `Metadata`, `Roles`, `Scopes`, `TTL`) и возвращает `id` и `secret`.
- `MiddlewarePriority() int`: Возвращает `6`, чтобы middleware выполнялся до `auth`.
- `Middleware() web.Middleware`: Читает ключ из `Section.Header`. Пустой заголовок пропускает запрос дальше. Невалидный, неизвестный, отозванный или истёкший ключ отклоняется с `401 Unauthorized` (`"invalid api key"`). Валидный ключ устанавливает `auth.Principal` с субъектом `"apikey:" + id`, `Extra["key_id"]`, `Extra["key_prefix"]`, опциональным `Extra["tenant_id"]`, ролями, правами и сроком действия ключа.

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
