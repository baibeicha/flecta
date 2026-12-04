# Package `web/sse`

Import path: `github.com/baibeicha/flecta/web/sse`

Server-Sent Events (SSE) streaming and pub/sub broker for `flecta/web`.

## Errors

- `ErrInvalidEvent`: Returned when an `Event` fails validation (e.g., `ID` or `Name` contains CR/LF or exceeds length limits).
- `ErrClosed`: Returned when subscribing to a closed `Broker`.

## Types & Functions

### `Event`

```go
type Event struct {
    ID    string
    Name  string
    Data  []byte
    Retry time.Duration
}
```

Represents a single SSE event (`id:`, `event:`, `data:`, `retry:`).

### `Option`

```go
type Option func(*config)
```

- `WithHeartbeat(d time.Duration) Option`: Configures periodic SSE comment heartbeats to keep the connection alive.

### `Writer`

Streams SSE events to the HTTP response.

#### `(w *Writer) Send(e Event) error`

Validates and writes `e` as an SSE frame and flushes the response.

#### `(w *Writer) SendJSON(name string, v any) error`

Marshals `v` as JSON and sends it as an `Event` with `Name: name`.

#### `(w *Writer) Comment(text string) error`

Writes an SSE comment line (`: <text>\n\n`) and flushes.

### `Stream(ctx context.Context, fn func(context.Context, *Writer) error, opts ...Option) error`

Sets SSE response headers (`Content-Type: text/event-stream`, `Cache-Control: no-cache`), creates a `*Writer`, runs `fn`, and handles optional heartbeats.

### `Broker`

In-memory pub/sub broker for named SSE streams with replay backlog (`Last-Event-ID`).

#### `NewBroker(capacity int) *Broker`

Creates a `*Broker` retaining up to `capacity` recent events per stream for `Last-Event-ID` replay.

#### `(b *Broker) Publish(stream string, ev Event)`

Publishes `ev` to all active subscribers of `stream` and appends it to the stream backlog.

#### `(b *Broker) Handler(stream string) any`

Returns a `web` handler function that streams events for `stream` (replaying missed events if `Last-Event-ID` is present).

#### `(b *Broker) Close() error`

Closes the broker and all active subscriber channels.

#### `(b *Broker) Shutdown(ctx context.Context) error`

Calls `b.Close()`.
