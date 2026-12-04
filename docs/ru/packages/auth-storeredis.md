# Пакет `storeredis`

Путь импорта: `github.com/baibeicha/flecta/auth/storeredis`

Redis-хранилище сессий, список отозванных токенов (denylist) и кэш защиты от replay для DPoP в `flecta/auth`. Импорт пакета регистрирует драйвер `"redis"` через `auth.RegisterStore`.

## Константы

- `DefaultPrefix = "flecta:session:"`: Префикс ключей сессий по умолчанию.
- `DefaultTTL = 24 * time.Hour`: Время жизни сессии по умолчанию.
- `DefaultAddr = "localhost:6379"`: Адрес Redis по умолчанию.
- `DefaultReplayPrefix = "flecta:dpop:jti:"`: Префикс ключей для `ReplayCache`.
- `DefaultReplayTTL = 10 * time.Minute`: TTL для `ReplayCache.Seen` при `ttl <= 0`.
- `DefaultRevokedPrefix = "flecta:auth:revoked:"`: Префикс ключей для `Revoker`.

## Переменные

- `ErrIndex`: Возвращается при ошибке обновления индекса `subject -> сессии` в `Put`, `Delete` или `DeleteBySubject`.

## Интерфейсы

### `Client`

Минимальное подмножество `go-redis`, необходимое для `Store` (реализуется `*redis.Client`).

```go
type Client interface {
    Get(ctx context.Context, key string) *redis.StringCmd
    Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
    Del(ctx context.Context, keys ...string) *redis.IntCmd
    SAdd(ctx context.Context, key string, members ...any) *redis.IntCmd
    SRem(ctx context.Context, key string, members ...any) *redis.IntCmd
    SMembers(ctx context.Context, key string) *redis.StringSliceCmd
    Expire(ctx context.Context, key string, ttl time.Duration) *redis.BoolCmd
}
```

### `ReplayClient`

Минимальное подмножество `go-redis`, необходимое для `ReplayCache` (реализуется `*redis.Client`).

```go
type ReplayClient interface {
    SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
}
```

### `RevokerClient`

Минимальное подмножество `go-redis`, необходимое для `Revoker` (реализуется `*redis.Client`).

```go
type RevokerClient interface {
    Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
    Del(ctx context.Context, keys ...string) *redis.IntCmd
    Exists(ctx context.Context, keys ...string) *redis.IntCmd
}
```

## Структуры

### `Store`

Redis-хранилище сессий, реализующее `auth.Store` и `auth.SubjectStore`.

#### Функции

- `New(client Client, opts ...Option) *Store`: Создаёт `Store` с `DefaultPrefix` и `DefaultTTL`.

#### Методы `Store`

- `Get(ctx context.Context, id string) (*auth.Session, bool)`: Читает и декодирует сессию по `id`.
- `Put(ctx context.Context, id string, sess *auth.Session) error`: Сохраняет `sess` в JSON и добавляет `id` в индекс субъекта.
- `Delete(ctx context.Context, id string) error`: Удаляет `id` из индекса субъекта и удаляет ключ сессии.
- `DeleteBySubject(ctx context.Context, subject string) error`: Удаляет все сессии субъекта и ключ индекса.
- `Close() error`: Закрывает внутренний клиент Redis, если он принадлежит `Store`.
- `Shutdown(context.Context) error`: Вызывает `Close()`.

### `ReplayCache`

Межинстансный кэш использованных `jti` для DPoP, реализующий `dpop.ReplayStore`.

#### Функции

- `NewReplayCache(client ReplayClient, opts ...ReplayOption) *ReplayCache`: Создаёт `ReplayCache` с `DefaultReplayPrefix`.

#### Методы `ReplayCache`

- `Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)`: Атомарно проверяет и записывает `jti` через `SET NX` с `ttl` (по умолчанию `DefaultReplayTTL`, если `ttl <= 0`).

### `Revoker`

Межинстансный denylist отозванных `jti`, реализующий `auth.Revoker`.

#### Функции

- `NewRevoker(client RevokerClient, opts ...RevokerOption) *Revoker`: Создаёт `Revoker` с `DefaultRevokedPrefix`.

#### Методы `Revoker`

- `Revoke(ctx context.Context, jti string, until time.Time) error`: Помечает `jti` отозванным до `until` (или удаляет ключ, если `until` уже в прошлом).
- `Revoked(ctx context.Context, jti string) (bool, error)`: Сообщает, отозван ли `jti`.

## Типы

### `Option`

```go
type Option func(*Store)
```

- `WithPrefix(prefix string) Option`: Задаёт префикс ключей сессий.
- `WithTTL(ttl time.Duration) Option`: Задаёт TTL сессий по умолчанию.

### `ReplayOption`

```go
type ReplayOption func(*ReplayCache)
```

- `WithReplayPrefix(p string) ReplayOption`: Задаёт префикс ключей кэша replay.

### `RevokerOption`

```go
type RevokerOption func(*Revoker)
```

- `WithRevokerPrefix(p string) RevokerOption`: Задаёт префикс ключей `Revoker`.
