# Пакет `web/websocket`

Путь импорта: `github.com/baibeicha/flecta/web/websocket`

WebSocket-обработчик и комнатный hub для `flecta/web` (на базе `github.com/coder/websocket`).

## Псевдонимы типов и константы

- `MessageType = coderws.MessageType`
  - `MessageText = coderws.MessageText`
  - `MessageBinary = coderws.MessageBinary`
- `StatusCode = coderws.StatusCode`
  - `StatusNormalClosure = coderws.StatusNormalClosure`
  - `StatusGoingAway = coderws.StatusGoingAway`
  - `StatusPolicyViolation = coderws.StatusPolicyViolation`
  - `StatusInternalError = coderws.StatusInternalError`

## Функции

### `CloseStatus(err error) StatusCode`

Извлекает код закрытия `StatusCode` из ошибки `Read`/`Write`, либо `-1`, если ошибка не связана с закрытием соединения.

### `Handle(ctx context.Context, fn func(context.Context, *Conn) error) error`

Выполняет upgrade текущего HTTP-запроса `web` до WebSocket, оборачивает соединение в `*Conn` и вызывает `fn`. Ошибки нормального закрытия подавляются.

## Типы

### `Conn`

Обёртка над `*coderws.Conn`.

- `(c *Conn) Read(ctx context.Context) (MessageType, []byte, error)`
- `(c *Conn) Write(ctx context.Context, typ MessageType, p []byte) error`
- `(c *Conn) Close(code StatusCode, reason string) error`
- `(c *Conn) Underlying() *coderws.Conn`

### `HubOption`

```go
type HubOption func(*Hub)
```

- `WithSendBuffer(n int) HubOption`: Задаёт размер буфера исходящих сообщений клиента.
- `WithPingInterval(d time.Duration) HubOption`: Задаёт интервал периодических WebSocket ping.

### `Hub`

Реестр WebSocket-клиентов по комнатам с поддержкой широковещательной рассылки.

#### `NewHub(opts ...HubOption) *Hub`

Создаёт новый `*Hub`.

#### `(h *Hub) Handle(ctx context.Context, room string, fn func(context.Context, *Client) error) error`

Выполняет upgrade запроса, регистрирует `*Client` в комнате `room` и запускает `fn`.

#### `(h *Hub) Broadcast(room string, data []byte) int`

Отправляет `data` всем клиентам в комнате `room`. Возвращает число клиентов, получивших сообщение.

#### `(h *Hub) Members(room string) []string`

Возвращает список `ID` всех клиентов в комнате `room`.

#### `(h *Hub) Count(room string) int`

Возвращает количество клиентов в комнате `room`.

#### `(h *Hub) Close() error`

Закрывает hub и отключает всех клиентов.

#### `(h *Hub) Shutdown(ctx context.Context) error`

Вызывает `h.Close()`.

### `Client`

Подключённый WebSocket-клиент в комнате `Hub`.

Поля:
- `ID string`
- `Room string`

Методы:
- `(c *Client) Send(data []byte) error`: Потокобезопасная неблокирующая постановка `data` в очередь отправки.
- `(c *Client) SendJSON(v any) error`: Сериализует `v` в JSON и вызывает `Send`.
- `(c *Client) Read(ctx context.Context) ([]byte, error)`: Читает следующее сообщение от клиента.
- `(c *Client) Close(code int, reason string) error`: Закрывает соединение клиента с кодом `code` и причиной `reason`.
