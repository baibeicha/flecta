# discovery

Пакет `discovery` (`github.com/baibeicha/flecta/discovery`) предоставляет примитивы обнаружения сервисов: резолверы адресов, балансировщики инстансов и кэширующий менеджер с периодическим обновлением. Зависит только от стандартной библиотеки Go.

## Константы

- `DefaultTTL = 30 * time.Second` — TTL кэша по умолчанию для DNS-резолвера и `Manager`.
- `DefaultTimeout = 5 * time.Second` — таймаут одного вызова `Resolve` в `Manager` по умолчанию.

## Переменные

- `ErrNotFound = errors.New("service not found")` — сервис не найден или не имеет инстансов.
- `ErrWatchUnsupported = errors.New("watch is not supported")` — резолвер не поддерживает `Watch`.
- `ErrInvalidService = errors.New("invalid service name")` — некорректное имя сервиса.
- `ErrClosed = errors.New("manager is closed")` — менеджер уже закрыт.

## Типы

### Instance

```go
type Instance struct {
	Addr     string            // host:port
	Weight   int               // <= 0 трактуется как 1
	Metadata map[string]string
}
```

### Resolver и реализации

```go
type Resolver interface {
	Resolve(ctx context.Context, service string) ([]Instance, error)
	Watch(ctx context.Context, service string, fn func([]Instance)) error
}
```

- `func NewStatic(services map[string][]Instance) Resolver` — создаёт статический резолвер из `map[service][]Instance` (копирует карту и `Metadata`).
- `func NewDNS(opts DNSOptions) Resolver` — создаёт резолвер SRV-записей с TTL-кэшем.
- `type DNSOptions struct` — настройки `NewDNS`:
  - `LookupSRV func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)`
  - `TTL time.Duration`
- `type ResolverFunc func(ctx context.Context, service string) ([]Instance, error)` — адаптер функции к `Resolver` (`Watch` возвращает `ErrWatchUnsupported`).
- `func (f ResolverFunc) Resolve(ctx context.Context, service string) ([]Instance, error)`
- `func (ResolverFunc) Watch(context.Context, string, func([]Instance)) error`

### Picker и реализации

```go
type Picker interface {
	Pick(instances []Instance) (Instance, bool)
}
```

- `func NewRoundRobin() Picker` — создаёт потокобезопасный round-robin балансировщик.
- `type RoundRobin struct`
  - `func (p *RoundRobin) Pick(instances []Instance) (Instance, bool)`
- `func NewWeighted() Picker` — создаёт потокобезопасный взвешенный случайный балансировщик.
- `type Weighted struct`
  - `func (p *Weighted) Pick(instances []Instance) (Instance, bool)`

### Manager и Option

- `type Manager struct` — кэширует ответы `Resolver` с fallback на устаревшие данные (stale-if-error) и периодическим фоновым обновлением.
- `func NewManager(r Resolver, opts ...Option) *Manager` — создаёт `Manager`.
- `func (m *Manager) Get(ctx context.Context, service string) ([]Instance, error)` — возвращает инстансы из кэша или через `Resolver` (при ошибке возвращает последнее успешное значение, если оно есть).
- `func (m *Manager) Watch(service string)` — добавляет сервис в фоновое обновление (идемпотентно).
- `func (m *Manager) Close() error` — останавливает фоновое обновление и ждёт завершения горутины (идемпотентно).
- `func (m *Manager) Shutdown(context.Context) error` — хук остановки DI (вызывает `Close`).
- `type Option func(*Manager)` — настраивает `Manager`.
- `func WithTTL(d time.Duration) Option` — задаёт TTL кэша (`<= 0` означает `DefaultTTL`).
- `func WithTimeout(d time.Duration) Option` — задаёт таймаут одного `Resolve` (`<= 0` отключает таймаут).
- `func WithRefreshInterval(d time.Duration) Option` — задаёт период фонового обновления (`<= 0` отключает фоновое обновление).
- `func WithErrorHandler(fn func(service string, err error)) Option` — задаёт обработчик ошибок для фоновых обновлений и `Get`.
