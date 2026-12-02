package websocket

import (
	"context"
	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta/web"
)

const (
	// defaultSendBuffer — размер очереди исходящих сообщений по умолчанию.
	defaultSendBuffer = 64
	// defaultPingInterval — период ping по умолчанию.
	defaultPingInterval = 30 * time.Second
	// writeTimeout ограничивает одну запись: зависший клиент не держит pump
	// бесконечно, после таймаута клиент отключается.
	writeTimeout = 10 * time.Second
	// closeGrace — сколько ждём write-pump после возврата fn, чтобы дослать
	// очередь. Зависшего клиента после этого закрываем принудительно.
	closeGrace = 2 * time.Second
)

var (
	// ErrHubClosed — хаб закрыт: новые соединения не принимаются.
	ErrHubClosed = errors.New("websocket: hub is closed")
	// ErrClientClosed — клиент уже отключён.
	ErrClientClosed = errors.New("websocket: client is closed")
	// ErrClientTooSlow — очередь отправки переполнена; клиент отключён.
	ErrClientTooSlow = errors.New("websocket: client send buffer is full")
)

// Hub — комната WebSocket-клиентов с broadcast и presence.
//
// Клиенты объединяются в комнаты по строковому имени. Broadcast рассылает
// сообщение всем клиентам комнаты и никогда не блокируется: у каждого клиента
// своя ограниченная очередь, при переполнении клиент отключается. Presence
// отдают Members и Count.
//
// Hub безопасен для конкурентного использования. Нулевое значение не готово к
// работе: используйте NewHub.
type Hub struct {
	mu     sync.RWMutex
	rooms  map[string]map[*Client]struct{}
	closed bool

	nextID       atomic.Uint64
	sendBuffer   int
	pingInterval time.Duration
}

// HubOption настраивает Hub при создании.
type HubOption func(*Hub)

// WithSendBuffer задаёт размер очереди исходящих сообщений одного клиента.
// При переполнении очереди клиент отключается. Значение n <= 0 игнорируется.
func WithSendBuffer(n int) HubOption {
	return func(h *Hub) {
		if n > 0 {
			h.sendBuffer = n
		}
	}
}

// WithPingInterval задаёт период ping для контроля живости соединения.
// d <= 0 отключает ping; клиент без ответа на ping отключается.
func WithPingInterval(d time.Duration) HubOption {
	return func(h *Hub) { h.pingInterval = d }
}

// NewHub создаёт хаб.
//
// По умолчанию очередь клиента — 64 сообщения, ping отправляется раз в 30
// секунд.
func NewHub(opts ...HubOption) *Hub {
	h := &Hub{
		rooms:        make(map[string]map[*Client]struct{}),
		sendBuffer:   defaultSendBuffer,
		pingInterval: defaultPingInterval,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Client — подключённый WebSocket-клиент.
//
// Поля ID и Room заполняет Hub и не должны изменяться прикладным кодом.
// Один читатель (Read) и один писатель (Send) могут работать одновременно;
// Send потокобезопасен и не блокируется.
type Client struct {
	ID   string
	Room string

	hub    *Hub
	conn   *Conn
	send   chan []byte
	done   chan struct{}
	cancel context.CancelFunc

	stopOnce sync.Once
	kicked   atomic.Bool
	closing  atomic.Bool
}

// Handle принимает WebSocket-соединение текущего запроса, регистрирует клиента
// в комнате room и вызывает fn для чтения.
//
// Это обычный web-хендлер:
//
//	r.GET("/ws", func(ctx context.Context) error {
//		return hub.Handle(ctx, "chat", func(ctx context.Context, c *websocket.Client) error {
//			for {
//				data, err := c.Read(ctx)
//				if err != nil {
//					return nil
//				}
//				_ = c.Send(data)
//			}
//		})
//	})
//
// Сразу после регистрации запускается write-pump: он забирает сообщения из
// очереди клиента и отправляет ping. fn получает контекст клиента: он
// отменяется, когда клиент отключён (переполнение очереди, ошибка записи,
// неудачный ping, Close хаба), поэтому чтение и другие ожидания в fn должны
// учитывать ctx.Done().
//
// Handle возвращает nil, если клиент закрыт штатно или отключён самим хабом;
// ошибку чтения — если её вернула fn. Сообщения, поставленные в очередь до
// возврата fn, write-pump старается дослать (не дольше closeGrace); после
// drop/Close очередь отбрасывается. Если хаб закрыт, Handle возвращает ошибку
// со статусом 503.
func (h *Hub) Handle(ctx context.Context, room string, fn func(context.Context, *Client) error) error {
	if fn == nil {
		return web.StatusError(http.StatusInternalServerError, "websocket: nil client handler")
	}
	if h.closedNow() {
		return h.closedError()
	}
	return Handle(ctx, func(ctx context.Context, conn *Conn) error {
		return h.serve(ctx, room, conn, fn)
	})
}

// closedError — ошибка закрытого хаба: 503 для web-диспетчера и ErrHubClosed
// для errors.Is.
func (h *Hub) closedError() error {
	return &web.Error{
		Status:  http.StatusServiceUnavailable,
		Message: "websocket: hub is closed",
		Err:     ErrHubClosed,
	}
}

// closedNow сообщает, закрыт ли хаб.
func (h *Hub) closedNow() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.closed
}

// serve обслуживает одно принятое соединение.
func (h *Hub) serve(ctx context.Context, room string, conn *Conn, fn func(context.Context, *Client) error) error {
	cctx, cancel := context.WithCancel(ctx)
	c := &Client{
		ID:     strconv.FormatUint(h.nextID.Add(1), 10),
		Room:   room,
		hub:    h,
		conn:   conn,
		send:   make(chan []byte, h.sendBuffer),
		done:   make(chan struct{}),
		cancel: cancel,
	}
	if err := h.register(c); err != nil {
		cancel()
		return err
	}
	defer c.cancel()

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		c.writePump(cctx)
	}()
	// Паника в fn не должна оставлять write-pump живым.
	defer c.stop(false)

	err := fn(cctx, c)
	c.stop(false)
	select {
	case <-pumpDone:
	case <-time.After(closeGrace):
		// Клиент не принимает данные: не держим хендлер, пока истечёт
		// writeTimeout, закрываем соединение и даём pump завершиться.
		_ = conn.Underlying().CloseNow()
		<-pumpDone
	}
	if c.kicked.Load() {
		// Клиента отключил сам хаб (drop/Close): это штатное завершение.
		return nil
	}
	return err
}

// register добавляет клиента в комнату.
func (h *Hub) register(c *Client) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return h.closedError()
	}
	room := h.rooms[c.Room]
	if room == nil {
		room = make(map[*Client]struct{})
		h.rooms[c.Room] = room
	}
	room[c] = struct{}{}
	return nil
}

// unregister удаляет клиента из комнаты. Повторный вызов безопасен.
func (h *Hub) unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	room := h.rooms[c.Room]
	if room == nil {
		return
	}
	delete(room, c)
	if len(room) == 0 {
		delete(h.rooms, c.Room)
	}
}

// stop помечает клиента остановленным, убирает его из комнаты и будит
// write-pump. При kicked=true контекст клиента отменяется сразу (жёсткий drop);
// при штатном завершении pump успевает дослать очередь, а контекст отменяет
// serve. Возвращает true, если остановка произошла именно этим вызовом.
func (c *Client) stop(kicked bool) (stopped bool) {
	if kicked {
		c.kicked.Store(true)
	}
	c.stopOnce.Do(func() {
		stopped = true
		c.closing.Store(true)
		close(c.done)
		c.hub.unregister(c)
		if kicked {
			c.cancel()
		}
	})
	return stopped
}

// drop отключает клиента немедленно, не дожидаясь close-хендшейка. Вызывается
// из write-pump, Broadcast и Hub.Close, поэтому закрытие соединения
// асинхронное: CloseNow ждёт завершения внутренних горутин coder/websocket и не
// должен задерживать вызывающего.
func (c *Client) drop() {
	if c.stop(true) {
		conn := c.conn
		go func() { _ = conn.Underlying().CloseNow() }()
	}
}

// Broadcast отправляет data всем клиентам комнаты и возвращает число клиентов,
// которым сообщение поставлено в очередь.
//
// Broadcast не блокируется: у каждого клиента ограниченная очередь, при
// переполнении клиент отключается (drop) и в результат не попадает. data
// копируется один раз, поэтому вызывающий может переиспользовать буфер сразу
// после возврата. Для закрытого хаба возвращает 0.
func (h *Hub) Broadcast(room string, data []byte) int {
	clients := h.snapshot(room)
	if len(clients) == 0 {
		return 0
	}
	payload := append([]byte(nil), data...)
	sent := 0
	for _, c := range clients {
		if err := c.enqueue(payload); err == nil {
			sent++
		}
	}
	return sent
}

// snapshot возвращает копию списка клиентов комнаты.
func (h *Hub) snapshot(room string) []*Client {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return nil
	}
	set := h.rooms[room]
	if len(set) == 0 {
		return nil
	}
	clients := make([]*Client, 0, len(set))
	for c := range set {
		clients = append(clients, c)
	}
	return clients
}

// Members возвращает отсортированный срез ID клиентов комнаты. Срез пуст,
// если комната пуста.
func (h *Hub) Members(room string) []string {
	h.mu.RLock()
	set := h.rooms[room]
	ids := make([]string, 0, len(set))
	for c := range set {
		ids = append(ids, c.ID)
	}
	h.mu.RUnlock()
	sort.Strings(ids)
	return ids
}

// Count возвращает число клиентов в комнате.
func (h *Hub) Count(room string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms[room])
}

// Shutdown закрывает хаб при остановке DI-контейнера.
func (h *Hub) Shutdown(context.Context) error { return h.Close() }

// Close закрывает хаб: новые соединения не принимаются, комнаты очищаются, а
// все активные клиенты отключаются. Повторный вызов безопасен и возвращает nil.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	var clients []*Client
	for _, room := range h.rooms {
		for c := range room {
			clients = append(clients, c)
		}
	}
	h.rooms = make(map[string]map[*Client]struct{})
	h.mu.Unlock()

	for _, c := range clients {
		c.drop()
	}
	return nil
}

// Send ставит data в очередь отправки клиента и возвращает управление сразу.
//
// Сообщение уходит текстовым фреймом; данные должны быть корректным UTF-8
// (обычно JSON). Если очередь переполнена, клиент отключается, а ошибка
// оборачивает ErrClientTooSlow. Для уже закрытого клиента возвращается
// ErrClientClosed.
func (c *Client) Send(data []byte) error {
	return c.enqueue(append([]byte(nil), data...))
}

// SendJSON сериализует v в JSON и ставит результат в очередь отправки.
func (c *Client) SendJSON(v any) error {
	data, err := jsonv2.Marshal(v, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return err
	}
	return c.enqueue(data)
}

// enqueue неблокирующе кладёт готовое сообщение в очередь; p не копируется и
// должен оставаться неизменным.
func (c *Client) enqueue(p []byte) error {
	if c.closing.Load() {
		return ErrClientClosed
	}
	select {
	case c.send <- p:
		return nil
	default:
		c.drop()
		return fmt.Errorf("%w: client %s", ErrClientTooSlow, c.ID)
	}
}

// Read читает одно сообщение клиента. Тип фрейма (text/binary) отбрасывается:
// возвращаются только данные.
//
// Размер входящего сообщения ограничен лимитом coder/websocket (32 КиБ по
// умолчанию); ограничение защищает сервер от раздувания памяти. Read
// блокируется до сообщения, ошибки или отмены ctx.
func (c *Client) Read(ctx context.Context) ([]byte, error) {
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// Close выполняет close-хендшейк с кодом code и причиной reason и отключает
// клиента от хаба. Код 0 заменяется на 1000 (StatusNormalClosure). Reason
// должен быть не длиннее 125 байт (ограничение WebSocket).
//
// Close может вызываться из fn и из других горутин; повторные вызовы
// безопасны. Close ждёт завершения хендшейка, поэтому из горячих путей
// (например, Broadcast) используется принудительный drop.
func (c *Client) Close(code int, reason string) error {
	if code == 0 {
		code = int(StatusNormalClosure)
	}
	c.stop(true)
	return c.conn.Close(StatusCode(code), reason)
}

// writePump — единственный писатель соединения: очередь, ping, обработка
// ошибок.
//
// Запись и ping используют один контекст клиента и ограниченные таймауты.
// Любая ошибка отключает клиента, чтобы Read в fn разблокировался.
func (c *Client) writePump(ctx context.Context) {
	var ticks <-chan time.Time
	interval := c.hub.pingInterval
	if interval > 0 {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		ticks = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			// Штатное завершение хендлера: досылаем уже поставленные в
			// очередь сообщения. При drop/Close очередь не нужна.
			if !c.kicked.Load() {
				c.drain(ctx)
			}
			return
		case data := <-c.send:
			if err := c.write(ctx, data); err != nil {
				c.drop()
				return
			}
		case <-ticks:
			if c.closing.Load() {
				continue
			}
			pctx, cancel := context.WithTimeout(ctx, interval)
			err := c.conn.Underlying().Ping(pctx)
			cancel()
			if err != nil {
				c.drop()
				return
			}
		}
	}
}

// drain дописывает очередь при штатном завершении.
func (c *Client) drain(ctx context.Context) {
	for {
		select {
		case data := <-c.send:
			if err := c.write(ctx, data); err != nil {
				return
			}
		default:
			return
		}
	}
}

// write отправляет одно сообщение с ограничением времени.
func (c *Client) write(ctx context.Context, data []byte) error {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, MessageText, data)
}
