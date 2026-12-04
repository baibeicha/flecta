# Пакет `web/sse`

Путь импорта: `github.com/baibeicha/flecta/web/sse`

Потоковая передача Server-Sent Events (SSE) и pub/sub-брокер для `flecta/web`.

## Ошибки

- `ErrInvalidEvent`: Возвращается, если `Event` не прошёл валидацию (например, `ID` или `Name` содержат CR/LF или превышают лимит длины).
- `ErrClosed`: Возвращается при подписке на закрытый `Broker`.

## Типы и функции

### `Event`

```go
type Event struct {
    ID    string
    Name  string
    Data  []byte
    Retry time.Duration
}
```

Одно SSE-событие (`id:`, `event:`, `data:`, `retry:`).

### `Option`

```go
type Option func(*config)
```

- `WithHeartbeat(d time.Duration) Option`: Включает периодическую отправку SSE-комментариев для поддержания соединения.

### `Writer`

Записывает SSE-события в HTTP-ответ.

#### `(w *Writer) Send(e Event) error`

Валидирует и записывает `e` как SSE-кадр, затем сбрасывает буфер (`Flush`).

#### `(w *Writer) SendJSON(name string, v any) error`

Сериализует `v` в JSON и отправляет как `Event` с `Name: name`.

#### `(w *Writer) Comment(text string) error`

Записывает SSE-комментарий (`: <text>\n\n`) и сбрасывает буфер.

### `Stream(ctx context.Context, fn func(context.Context, *Writer) error, opts ...Option) error`

Устанавливает заголовки SSE (`Content-Type: text/event-stream`, `Cache-Control: no-cache`), создаёт `*Writer`, вызывает `fn` и управляет опциональным heartbeat.

### `Broker`

In-memory pub/sub-брокер для именованных потоков SSE с буфером истории (`Last-Event-ID`).

#### `NewBroker(capacity int) *Broker`

Создаёт `*Broker`, хранящий до `capacity` последних событий на поток для досыпки по `Last-Event-ID`.

#### `(b *Broker) Publish(stream string, ev Event)`

Публикует `ev` всем активным подписчикам `stream` и добавляет событие в историю потока.

#### `(b *Broker) Handler(stream string) any`

Возвращает обработчик для `web`, транслирующий события потока `stream` (с досыпкой пропущенных событий по `Last-Event-ID`).

#### `(b *Broker) Close() error`

Закрывает брокер и каналы всех активных подписчиков.

#### `(b *Broker) Shutdown(ctx context.Context) error`

Вызывает `b.Close()`.
