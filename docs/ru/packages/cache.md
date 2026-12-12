# cache

Пакет `cache` (`github.com/baibeicha/flecta/cache`) предоставляет базовые примитивы кэширования для `flecta`: хранение с TTL, `GetOrLoad` с singleflight, версионную инвалидацию по тегам, наблюдателей (метрики) и распределённую защиту от cache stampede (`LockedGetOrLoad`).

## Константы

- `DefaultTTL = 5 * time.Minute` — TTL по умолчанию, если передано `0`.

## Функции

- `func GetJSON[T any](ctx context.Context, c Cache, key string) (T, bool, error)` — читает и декодирует JSON-значение.
- `func SetJSON[T any](ctx context.Context, c Cache, key string, v T, ttl time.Duration) error` — кодирует и записывает JSON-значение.
- `func GetOrLoad[T any](ctx context.Context, c Cache, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error)` — возвращает значение из кэша или загружает его через `load` с дедупликацией конкурентных промахов в рамках процесса (singleflight `DoContext` с поддержкой отмены `ctx` для ожидающих вызовов и безопасной очисткой/пробросом паники).
- `func ForgetFlight(key string)` — удаляет `key` из пакетной группы singleflight, чтобы последующие вызовы `GetOrLoad` запускали новую загрузку, не ожидая текущего in-flight вызова.
- `func LockedGetOrLoad[T any](ctx context.Context, c Cache, locker Locker, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error)` — возвращает значение из кэша или загружает его под распределённой блокировкой `Locker` (с fail-open при недоступности блокировки или истечении `ctx`).
- `func Key(namespace string, parts ...string) string` — собирает ключ из `namespace` и `parts` через `":"`.
- `func HashKey(namespace, query string, args ...any) string` — формирует детерминированный ключ для запроса и JSON-сериализуемых аргументов.
- `func NamespaceOf(key string) string` — возвращает namespace из ключа (часть до первого `":"`).
- `func VersionedKey(ctx context.Context, c Cache, tags []string, key string) (string, error)` — добавляет версии тегов в ключ (например, `"users:v42:by_id:1"`).
- `func RegisterObserver(o Observer)` — регистрирует глобального наблюдателя кэша.
- `func Notify(ctx context.Context, ev Event)` — рассылает событие зарегистрированным наблюдателям.

## Типы

### Cache

```go
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Version(ctx context.Context, tag string) (uint64, error)
	Bump(ctx context.Context, tags ...string) error
}
```

### Locker

```go
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (release func(), ok bool, err error)
}
```

### VersionCache

- `type VersionCache struct { Cache }` — оборачивает `Cache` локальным кэшем версий тегов (по умолчанию `1s`).
- `func NewVersionCache(c Cache, ttl time.Duration) Cache` — создаёт `VersionCache`.
- `func (v *VersionCache) Version(ctx context.Context, tag string) (uint64, error)` — читает версию тега из локального кэша или бэкенда.
- `func (v *VersionCache) Bump(ctx context.Context, tags ...string) error` — инкрементирует версии тегов в бэкенде и сбрасывает локальные записи.
- `func (v *VersionCache) Invalidate(tag string)` — сбрасывает локально закэшированную версию тега без обращения к бэкенду.

### Event и Observer

```go
type Event struct {
	Op        string // get | set | delete | bump | load
	Namespace string
	Key       string
	Result    string // hit | miss | ok | error
	Duration  time.Duration
	Err       error
}

type Observer interface {
	Observe(ctx context.Context, ev Event)
}

type ObserverFunc func(ctx context.Context, ev Event)
```

- `func (f ObserverFunc) Observe(ctx context.Context, ev Event)` — реализует `Observer`.
