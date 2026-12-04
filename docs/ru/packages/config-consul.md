# Пакет `config/consul`

Путь импорта: `github.com/baibeicha/flecta/config/consul`

Провайдер конфигурации Consul KV для `flecta/config`. Использует только стандартную библиотеку Go (`net/http`, `encoding/json`) без зависимости от `hashicorp/consul/api`.

## Константы

- `DefaultAddr = "http://127.0.0.1:8500"` — адрес HTTP API Consul по умолчанию.
- `DefaultPrefix = "flecta"` — префикс KV по умолчанию.
- `DefaultTimeout = 5 * time.Second` — таймаут одного HTTP-запроса по умолчанию.

## Переменные

Сентинельные ошибки, сопоставляемые через `errors.Is`:

- `ErrNotFound` — ключ не найден (HTTP 404) или пустой ответ списка.
- `ErrForbidden` — доступ запрещён (HTTP 403).
- `ErrUnauthorized` — токен отсутствует или недействителен (HTTP 401).
- `ErrClosed` — клиент закрыт вызовом `Close`.

## Типы

### `Section`

Секция конфигурации по пути `flecta.consul`:

```go
type Section struct {
	Addr       string        `json:"addr" default:"http://127.0.0.1:8500"`
	Token      config.Secret `json:"token"`
	Prefix     string        `json:"prefix" default:"flecta"`
	Datacenter string        `json:"datacenter"`
	Timeout    time.Duration `json:"timeout" default:"5s"`
}
```

- `Addr` — адрес HTTP API Consul (`http` или `https`; без схемы подставляется `http`).
- `Token` — ACL-токен Consul, передаётся только в заголовке `X-Consul-Token`.
- `Prefix` — корневой префикс KV для `Get` и `List`.
- `Datacenter` — датацентр Consul (параметр `dc`); пустое значение означает датацентр агента.
- `Timeout` — таймаут одного HTTP-запроса.

### `Option`

```go
type Option func(*options)
```

Настраивает `Client` поверх `Section`.

### `Client`

```go
type Client struct {
	// неэкспортируемые поля
}
```

Потокобезопасный HTTP-клиент Consul KV. По умолчанию запрещает редиректы на другой хост для защиты `X-Consul-Token` и ограничивает размер тела ответа 16 МиБ.

#### Методы

- `func (c *Client) Get(ctx context.Context, key string) (map[string]any, error)` — читает `<Prefix>/<key>` через `GET /v1/kv/...`. Если декодированное значение является JSON-объектом, возвращает его как есть; иначе оборачивает значение под последним сегментом пути ключа. Пустые/null значения становятся `""`.
- `func (c *Client) List(ctx context.Context, prefix string) (map[string]any, error)` — рекурсивно читает ключи под `<Prefix>/<prefix>/` (`?recurse`). Возвращает карту с ключами относительно корня списка. Ключи-каталоги (оканчивающиеся на `/`) и точный корневой ключ пропускаются. Возвращает `ErrNotFound`, если результат пуст.
- `func (c *Client) Close() error` — идемпотентно закрывает клиент и его idle HTTP-соединения. Последующие вызовы `Get`/`List` возвращают `ErrClosed`.
- `func (c *Client) Shutdown(context.Context) error` — реализует lifecycle-контракт `flecta`, вызывая `Close()`.

### `Error`

```go
type Error struct {
	StatusCode int
	Method     string
	Path       string
}
```

Возвращается при ответе Consul с HTTP-статусом, отличным от 200. Тело ответа в сообщение об ошибке не включается.

#### Методы

- `func (e *Error) Error() string` — форматирует метод, путь и HTTP-статус.
- `func (e *Error) Is(target error) bool` — сопоставляет `StatusCode` с `ErrNotFound` (404), `ErrForbidden` (403) и `ErrUnauthorized` (401).

## Функции

- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` с секцией `flecta.consul` и `*Client` (`New`).
- `func Enable()` — идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
- `func WithHTTPClient(hc *http.Client) Option` — подменяет используемый `*http.Client` (таймаут запроса по-прежнему задаётся `Section.Timeout`).
- `func New(cfg *Section) (*Client, error)` — создаёт `Client` по `Section` без сетевых запросов.
- `func NewWithOptions(cfg *Section, opts ...Option) (*Client, error)` — создаёт `Client` по `Section` с опциями `Option`. Нулевые `Addr`, `Prefix` и `Timeout` заменяются значениями по умолчанию.
