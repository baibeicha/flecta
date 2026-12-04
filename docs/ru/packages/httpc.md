# Пакет `httpc`

Путь импорта: `github.com/baibeicha/flecta/httpc`

Управляемый исходящий HTTP-клиент с типизированными JSON-хелперами, ретраями, редакцией секретов и наблюдаемостью.

## Ошибки

- `ErrAbsoluteURL`: Возвращается при передаче абсолютного URL клиенту без `AllowAbsoluteURLs`.
- `ErrPathEscape`: Возвращается, если относительный URL выходит за пределы пути `BaseURL`.

## Конфигурация

### `Section`

Секция конфигурации, привязанная к `flecta.httpc`.

```go
type Section struct {
    Clients map[string]ClientConfig `json:"clients"`
}
```

### `ClientConfig`

```go
type ClientConfig struct {
    BaseURL           string            `json:"base_url" validate:"required"`
    Timeout           time.Duration     `json:"timeout" default:"10s"`
    Retries           int               `json:"retries" default:"0"`
    RetryWait         time.Duration     `json:"retry_wait" default:"100ms"`
    MaxRetryAfter     time.Duration     `json:"max_retry_after"`
    AllowHTTP         bool              `json:"allow_http"`
    AllowAbsoluteURLs bool              `json:"allow_absolute_urls"`
    AllowedHosts      []string          `json:"allowed_hosts"`
    Debug             bool              `json:"debug"`
    Headers           map[string]string `json:"headers"`
}
```

- `BaseURL`: Базовый URL для относительных путей (требуется `https://`, кроме loopback или при `AllowHTTP=true`).
- `Timeout`: Таймаут запроса (по умолчанию `10s`).
- `Retries`: Число повторных попыток для идемпотентных/повторяемых запросов при временных ошибках или `429`/`5xx` (по умолчанию `0`).
- `RetryWait`: Базовая пауза экспоненциального backoff (по умолчанию `100ms`).
- `MaxRetryAfter`: Верхняя граница задержки по заголовку `Retry-After`.
- `AllowHTTP`: Разрешает `http://` в `BaseURL` для не-loopback хостов.
- `AllowAbsoluteURLs`: Разрешает передавать абсолютные URL в `Get`/`Post` и др.
- `AllowedHosts`: Обязательный allowlist хостов (`host` или `host:port`) при `AllowAbsoluteURLs=true`.
- `Debug`: Включает отредактированный сниппет тела ответа в текст `*Error.Error()`.
- `Headers`: Заголовки по умолчанию (не отправляются на чужие хосты при абсолютных URL).

## Типы и функции

### `Manager`

Набор именованных клиентов `*Client`, собранных из `Section`.

#### `NewManager(cfg *Section, log *slog.Logger) (*Manager, error)`

Проверяет `BaseURL` каждого клиента, применяет значения по умолчанию и создаёт `*Manager`. Допускает `nil` или пустую `Section`.

#### `(m *Manager) Client(name string) (*Client, error)`

Возвращает `*Client` по имени или ошибку, если клиент не найден.

#### `(m *Manager) Default() (*Client, error)`

Возвращает клиента `"default"` (или единственного клиента, если он один).

### `Client`

Исходящий HTTP-клиент.

#### `(c *Client) WithHeader(key, value string) *Client`

Возвращает поверхностную копию `c` с добавленным заголовком по умолчанию.

#### `(c *Client) WithTokenSource(fn func(context.Context) string) *Client`

Возвращает поверхностную копию `c`, выставляющую `Authorization: Bearer <token>` на каждый запрос через `fn`.

#### `(c *Client) Do(ctx context.Context, req *http.Request, out any) (*http.Response, error)`

Выполняет `req` с ретраями и наблюдаемостью, опционально декодируя JSON-ответ в `out`. Ответы с кодом не 2xx возвращают `*Error`.

### Типизированные хелперы

- `Get[T any](ctx context.Context, c *Client, path string) (T, error)`
- `Post[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Put[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Patch[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error)`
- `Delete[T any](ctx context.Context, c *Client, path string) (T, error)`

### `Error`

```go
type Error struct {
    Status int
    Code   string
    Body   []byte
    // contains filtered or unexported fields
}
```

- `(e *Error) Error() string`: Форматирует статус, опциональный код и опциональный отредактированный сниппет тела (при `Debug=true`).

### Наблюдаемость

- `Event`:
  ```go
  type Event struct {
      Client   string
      Method   string
      URL      string
      Status   int
      Duration time.Duration
      Err      error
  }
  ```
- `Observer`:
  ```go
  type Observer interface {
      Observe(ctx context.Context, ev Event)
  }
  ```
- `RegisterObserver(o Observer)`: Регистрирует глобального наблюдателя (игнорирует `nil`).

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.httpc` и `NewManager`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
