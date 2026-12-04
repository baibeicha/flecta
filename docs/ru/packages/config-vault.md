# Пакет `config/vault`

Путь импорта: `github.com/baibeicha/flecta/config/vault`

Провайдер конфигурации HashiCorp Vault KV (v1 и v2) для `flecta/config`. Использует только стандартную библиотеку Go (`net/http`, `encoding/json`) без зависимости от внешнего Vault SDK.

## Константы

- `DefaultMount = "secret"` — mount KV-движка по умолчанию.
- `DefaultKVVersion = 2` — версия KV-движка по умолчанию.
- `DefaultTimeout = 5 * time.Second` — таймаут одного HTTP-запроса по умолчанию.
- `DefaultWatchInterval = 30 * time.Second` — период опроса в `Watch` по умолчанию.

## Переменные

Сентинельные ошибки, сопоставляемые через `errors.Is`:

- `ErrNotFound` — секрет не найден (HTTP 404 или `null` в `data`).
- `ErrForbidden` — доступ запрещён (HTTP 403).
- `ErrUnauthorized` — токен отсутствует или недействителен (HTTP 401).
- `ErrClosed` — клиент закрыт вызовом `Close`.

## Типы

### `Section`

Секция конфигурации по пути `flecta.vault`:

```go
type Section struct {
	Addr          string        `json:"addr" validate:"required"`
	Token         config.Secret `json:"token"`
	Mount         string        `json:"mount" default:"secret"`
	Path          string        `json:"path" validate:"required"`
	KVVersion     int           `json:"kv_version" default:"2"`
	Timeout       time.Duration `json:"timeout" default:"5s"`
	WatchInterval time.Duration `json:"watch_interval" default:"30s"`
	AllowHTTP     bool          `json:"allow_http"`
}
```

- `Addr` — адрес Vault (без схемы подставляется `https`; `http://` допускается только для loopback или при `AllowHTTP = true`).
- `Token` — токен Vault, передаётся только в заголовке `X-Vault-Token`.
- `Mount` — mount KV-движка.
- `Path` — путь секрета по умолчанию для `Get` и `Watch` при пустом `path`.
- `KVVersion` — версия KV-движка (`1` или `2`).
- `Timeout` — таймаут одного HTTP-запроса.
- `WatchInterval` — период опроса в `Watch`.
- `AllowHTTP` — разрешает незашифрованный `http://` вне loopback.

#### Методы

- `func (s *Section) Validate() error` — проверяет, что `KVVersion` равен `0`, `1` или `2`.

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

Потокобезопасный HTTP-клиент Vault KV. Оборачивает `CheckRedirect` для запрета смены хоста при редиректах (защита `X-Vault-Token`) и ограничивает размер тела ответа 4 МиБ.

#### Методы

- `func (c *Client) Get(ctx context.Context, path string) (map[string]any, error)` — запрашивает поля секрета по пути `path` (или `Section.Path`, если `path` пуст).
- `func (c *Client) Props(ctx context.Context, path string) (*config.Props, error)` — запрашивает секрет и возвращает представление `*config.Props` на его поля.
- `func (c *Client) Bind(ctx context.Context, path string, dst any) error` — запрашивает секрет и декодирует его в `dst` через строгий `Props.Bind` (без `default`-тегов и `Validate`).
- `func (c *Client) Watch(ctx context.Context, path string, fn func(map[string]any)) error` — опрашивает `path` с периодом `WatchInterval` и вызывает `fn` при первом получении и при каждом изменении карты полей (`reflect.DeepEqual`). Блокируется до отмены `ctx` или ошибки запроса.
- `func (c *Client) Close() error` — идемпотентно закрывает клиент и его idle HTTP-соединения. Последующие вызовы возвращают `ErrClosed`.
- `func (c *Client) Shutdown(context.Context) error` — реализует lifecycle-контракт `flecta`, вызывая `Close()`.

### `Error`

```go
type Error struct {
	StatusCode int
	Method     string
	Path       string
	Messages   []string
}
```

Возвращается при ответе Vault с HTTP-статусом, отличным от 200.

#### Методы

- `func (e *Error) Error() string` — форматирует метод, путь, HTTP-статус и сообщения об ошибках Vault, если они есть.
- `func (e *Error) Is(target error) bool` — сопоставляет `StatusCode` с `ErrNotFound` (404), `ErrForbidden` (403) и `ErrUnauthorized` (401).

## Функции

- `func Module() flecta.Component` — возвращает stateless-бандл `flecta.Component` с секцией `flecta.vault` и `*Client` (`New`).
- `func Enable()` — идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
- `func WithHTTPClient(hc *http.Client) Option` — подменяет используемый `*http.Client` (клонирует его и оборачивает `CheckRedirect` защитой от смены хоста).
- `func WithWatchInterval(d time.Duration) Option` — переопределяет `Section.WatchInterval`.
- `func New(cfg *Section) (*Client, error)` — создаёт `Client` по `Section` без сетевых запросов.
- `func NewWithOptions(cfg *Section, opts ...Option) (*Client, error)` — создаёт `Client` по `Section` с опциями `Option`.
