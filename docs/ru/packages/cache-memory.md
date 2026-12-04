# cache/memory

Пакет `memory` (`github.com/baibeicha/flecta/cache/memory`) — потокобезопасный in-memory LRU-драйвер для `flecta/cache`. Истёкшие записи удаляются лениво при чтении; фоновые горутины не запускаются.

## Функции

- `func Enable()` — регистрирует секцию конфига `flecta.cache.memory` и компонент `*Cache` в `flecta` (идемпотентно).
- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` для `cache/memory`.

## Типы

### Cache

- `type Cache struct` — in-memory LRU-реализация `cache.Cache`. Нулевое значение готово к использованию с настройками по умолчанию.
- `func New(cfg *Section) *Cache` — создаёт `Cache` по секции `cfg` (по умолчанию: `10000` записей, TTL `5m`).
- `func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error)` — возвращает копию значения по ключу, обновляя позицию в LRU или удаляя запись при истечении TTL.
- `func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error` — сохраняет копию `val` с `ttl` (неположительное значение берёт `DefaultTTL`), вытесняя самую давно использованную запись при переполнении.
- `func (c *Cache) Delete(ctx context.Context, key string) error` — удаляет ключ.
- `func (c *Cache) Version(_ context.Context, tag string) (uint64, error)` — возвращает текущую версию тега (`0`, если не инкрементировалась).
- `func (c *Cache) Bump(ctx context.Context, tags ...string) error` — инкрементирует версии тегов.
- `func (c *Cache) Len() int` — возвращает число записей (включая ещё не вычищенные истёкшие).

### Section

```go
type Section struct {
	MaxEntries int           `json:"max_entries" default:"10000"`
	DefaultTTL time.Duration `json:"default_ttl" default:"5m"`
}
```
