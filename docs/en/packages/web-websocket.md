# Package `web/websocket`

Import path: `github.com/baibeicha/flecta/web/websocket`

WebSocket handler and room-based pub/sub hub for `flecta/web` (backed by `github.com/coder/websocket`).

## Type Aliases & Constants

- `MessageType = coderws.MessageType`
  - `MessageText = coderws.MessageText`
  - `MessageBinary = coderws.MessageBinary`
- `StatusCode = coderws.StatusCode`
  - `StatusNormalClosure = coderws.StatusNormalClosure`
  - `StatusGoingAway = coderws.StatusGoingAway`
  - `StatusPolicyViolation = coderws.StatusPolicyViolation`
  - `StatusInternalError = coderws.StatusInternalError`

## Functions

### `CloseStatus(err error) StatusCode`

Extracts the WebSocket close `StatusCode` from a `Read`/`Write` error, or `-1` if the error is not a close error.

### `Handle(ctx context.Context, fn func(context.Context, *Conn) error) error`

Upgrades the current `web` HTTP request to a WebSocket connection, wraps it in `*Conn`, and invokes `fn`. Normal close errors are suppressed.

## Types

### `Conn`

Thin wrapper around `*coderws.Conn`.

- `(c *Conn) Read(ctx context.Context) (MessageType, []byte, error)`
- `(c *Conn) Write(ctx context.Context, typ MessageType, p []byte) error`
- `(c *Conn) Close(code StatusCode, reason string) error`
- `(c *Conn) Underlying() *coderws.Conn`

### `HubOption`

```go
type HubOption func(*Hub)
```

- `WithSendBuffer(n int) HubOption`: Sets per-client outbound channel capacity.
- `WithPingInterval(d time.Duration) HubOption`: Sets periodic WebSocket ping interval.

### `Hub`

Room-based WebSocket client registry and broadcaster.

#### `NewHub(opts ...HubOption) *Hub`

Creates a new `*Hub`.

#### `(h *Hub) Handle(ctx context.Context, room string, fn func(context.Context, *Client) error) error`

Upgrades the request, registers a `*Client` in `room`, and runs `fn`.

#### `(h *Hub) Broadcast(room string, data []byte) int`

Sends `data` to all clients in `room`. Returns the number of clients that received the message.

#### `(h *Hub) Members(room string) []string`

Returns the IDs of all clients currently in `room`.

#### `(h *Hub) Count(room string) int`

Returns the number of clients currently in `room`.

#### `(h *Hub) Close() error`

Closes the hub and disconnects all clients.

#### `(h *Hub) Shutdown(ctx context.Context) error`

Calls `h.Close()`.

### `Client`

Represents a connected WebSocket client inside a `Hub` room.

Fields:
- `ID string`
- `Room string`

Methods:
- `(c *Client) Send(data []byte) error`: Non-blocking, thread-safe enqueue of `data` for writing.
- `(c *Client) SendJSON(v any) error`: Marshals `v` as JSON and calls `Send`.
- `(c *Client) Read(ctx context.Context) ([]byte, error)`: Reads the next message payload from the client.
- `(c *Client) Close(code int, reason string) error`: Closes the client connection with `code` and `reason`.
