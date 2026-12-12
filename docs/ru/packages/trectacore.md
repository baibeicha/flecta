# Пакет `trectacore`

`import "github.com/baibeicha/flecta/trectacore"`

Интегрирует `github.com/baibeicha/trectacore` в контейнер приложения `flecta`. Привязывает опциональную секцию конфигурации `"trecta"`, регистрирует `*Service` и `*trectacore.Engine` в DI, пересылает события движка в `events.Bus`, добавляет проверку готовности `"trectacore"` в `health.Registry` и корректно останавливает движок при завершении приложения.

## Типы

### `Option`
```go
type Option func(*options)
```
Настройка модуля `trectacore` и `Service`.

### `ServiceDeps`
```go
type ServiceDeps struct {
	di.In

	Config *tc.Config       `optional:"true"`
	Bus    *events.Bus      `optional:"true"`
	Health *health.Registry `optional:"true"`
	Logger *slog.Logger     `optional:"true"`
}
```
Зависимости DI, принимаемые `NewService`.

### `Service`
```go
type Service struct { /* неэкспортируемые поля */ }
```
Управляет `trectacore.Engine` в рамках жизненного цикла приложения `flecta`.

#### Методы
- `func (s *Service) Init(ctx context.Context) error` — Запускает фоновую пересылку событий в `events.Bus`, регистрирует проверку здоровья `"trectacore"` в `health.Registry` и запускает настроенные входящие слушатели.
- `func (s *Service) Shutdown(ctx context.Context) error` — Останавливает пересылку событий и завершает работу `Engine`. Идемпотентен.
- `func (s *Service) HealthCheck(ctx context.Context) error` — Проверяет, что `Engine` активен и не остановлен.
- `func (s *Service) Engine() *tc.Engine` — Возвращает базовый `*trectacore.Engine`.
- `func (s *Service) RoundTripper(opts ...tc.ClientOption) http.RoundTripper` — Возвращает `http.RoundTripper`, подчиняющийся политикам `Engine`.
- `func (s *Service) HTTPClient(opts ...tc.ClientOption) *http.Client` — Возвращает `*http.Client` на базе `RoundTripper` с таймаутом `DialTimeout` (по умолчанию 30s, если значение не положительное).
- `func (s *Service) DialContext(ctx context.Context, network, addr string) (net.Conn, error)` — Открывает исходящее соединение через политики маршрутизации и SSRF `Engine`.
- `func (s *Service) Reload(cfg *tc.Config) error` — Валидирует `cfg` и атомарно обновляет конфигурацию `Engine`.

## Функции

- `func DefaultConfig() *tc.Config` — Возвращает базовую безопасную конфигурацию `trectacore`.
- `func Module(opts ...Option) flecta.Component` — Возвращает stateless-бандл `flecta`, привязывающий секцию `"trecta"` и предоставляющий `*Service` и `*trectacore.Engine`.
- `func Enable(opts ...Option)` — Однократно регистрирует модуль `trectacore` в глобальном реестре `flecta` (через `UseOnce`).
- `func NewService(deps ServiceDeps) (*Service, error)` — Создаёт `Service` с настройками по умолчанию.
- `func NewServiceWithOptions(deps ServiceDeps, opts ...Option) (*Service, error)` — Создаёт `Service` с переданными `opts`.
- `func WithConfig(cfg *tc.Config) Option` — Переопределяет секцию конфига `"trecta"` значением `cfg`.
- `func WithTransportRegistry(reg *transport.Registry) Option` — Задаёт явный `transport.Registry` для `Engine`.
- `func WithRegistryHook(fn func(*transport.Registry)) Option` — Регистрирует хук, вызываемый на `transport.Registry` (по умолчанию `presets.DefaultRegistry()`) перед созданием `Engine`.
- `func WithInboundRegistry(reg *inbound.Registry) Option` — Задаёт явный `inbound.Registry` для `Engine`.
- `func WithInboundRegistryHook(fn func(*inbound.Registry)) Option` — Регистрирует хук, вызываемый на `inbound.Registry` (по умолчанию `presets.DefaultInboundRegistry()`) перед созданием `Engine`.
- `func WithEngineOptions(opts ...tc.Option) Option` — Добавляет низкоуровневые опции `trectacore.Option`, передаваемые в `trectacore.New`.
- `func WithClientOptions(opts ...tc.ClientOption) Option` — Добавляет опции `trectacore.ClientOption` по умолчанию для `RoundTripper` и `HTTPClient`.
- `func WithDialOptions(opts ...tc.DialOption) Option` — Добавляет опции `trectacore.DialOption` по умолчанию для `DialContext`.
