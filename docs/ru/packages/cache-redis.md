# cache/redis

Пакет `redis` (`github.com/baibeicha/flecta/cache/redis`) — Redis-драйвер для `flecta/cache` на базе `go-redis`. Поддерживает префиксы ключей, pub/sub-инвалидацию версий тегов (`Watch`) и распределённые блокировки (`Locker`).

## Константы

- `DefaultAddr = "localhost:6379"` — адрес Redis по умолчанию.
- `DefaultPrefix = "flecta:cache:"` — префикс ключей по умолчанию.
- `DefaultTTL = cache.DefaultTTL` — TTL записей по умолчанию.
- `DefaultLockTTL = 10 * time.Second` — TTL аренды блокировки по умолчанию при неположительном значении в `Acquire`.
- `DefaultLockPrefix = DefaultPrefix + "lock:"` — префикс ключей блокировок по умолчанию.

## Функции

- `func Connect(ctx context.Context, cfg *Section) (*redis.Client, error)` — создаёт клиент `go-redis` и проверяет соединение с помощью `Ping` (таймаут 2s).
- `func Enable()` — регистрирует секцию конфига `flecta.cache.redis` и компонент `*Cache` в `flecta` (идемпотентно).
- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` для `cache/redis`.

## Типы

### Cache

- `type Cache struct` — Redis-реализация `cache.Cache`.
- `func New(client Client, opts ...Option) *Cache` — создаёт `Cache` поверх `client`.
- `func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error)` — читает значение по ключу `Prefix+key`.
- `func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error` — сохраняет значение с `ttl` (неположительное значение берёт `DefaultTTL`).
- `func (c *Cache) Delete(ctx context.Context, key string) error` — удаляет `Prefix+key`.
- `func (c *Cache) Version(ctx context.Context, tag string) (uint64, error)` — читает текущую версию тега `tag`.
- `func (c *Cache) Bump(ctx context.Context, tags ...string) error` — инкрементирует версии тегов и публикует их в канал `<Prefix>invalidate` (best-effort).
- `func (c *Cache) Watch(ctx context.Context, onInvalidate func(tag string)) error` — подписывается на `<Prefix>invalidate` и вызывает `onInvalidate` для каждого инвалидированного тега.

### Locker

- `type Locker struct` — Redis-реализация `cache.Locker` на базе атомарного `SET NX PX` и Lua-скрипта освобождения.
- `func NewLocker(client Client) *Locker` — создаёт `Locker` поверх `client`.
- `func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (func(), bool, error)` — пытается захватить блокировку `key` на `ttl`, возвращая функцию `release` с проверкой токена.

### Option

- `type Option func(*Cache)` — настраивает `Cache`.
- `func WithPrefix(prefix string) Option` — задаёт префикс ключей (по умолчанию `DefaultPrefix`).
- `func WithTTL(ttl time.Duration) Option` — задаёт TTL записей по умолчанию (неположительное значение — без истечения).

### Section

```go
type Section struct {
	Addr     string        `json:"addr" default:"localhost:6379"`
	Username string        `json:"username"`
	Password config.Secret `json:"password"`
	DB       int           `json:"db" default:"0"`
	Prefix   string        `json:"prefix" default:"flecta:cache:"`
	TTL      time.Duration `json:"ttl" default:"5m"`
	TLS      *TLSSection   `json:"tls"`
}
```

### TLSSection

```go
type TLSSection struct {
	CAFile             string `json:"ca_file"`
	CertFile           string `json:"cert_file"`
	KeyFile            string `json:"key_file"`
	ServerName         string `json:"server_name"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	AllowInsecure      bool   `json:"allow_insecure"`
}
```
