package sse

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/baibeicha/flecta/web"
)

const (
	// defaultBrokerCapacity — размер истории одного stream по умолчанию.
	defaultBrokerCapacity = 64
	// subscriberBuffer — размер очереди событий одного подписчика. При
	// переполнении подписчик отключается, чтобы Publish не блокировался.
	subscriberBuffer = 64
)

// ErrClosed — брокер уже закрыт: новые подписки не принимаются.
var ErrClosed = errors.New("sse: broker is closed")

// Broker — SSE-хаб с буфером последних событий на каждый stream.
//
// Каждый stream хранит последние capacity событий. Подписчик получает
// пропущенные события по Last-Event-ID, затем — новые. Буфер ограничен, поэтому
// память не растёт с числом событий; история stream живёт до Close брокера
// (в том числе когда у stream нет активных подписчиков — иначе reconnect не мог
// бы догнать поток).
//
// Publish никогда не блокируется: у каждого подписчика ограниченная очередь.
// Медленный подписчик отключается (его поток SSE завершается), а клиент
// переподключается с Last-Event-ID и получает пропущенное из буфера.
//
// Broker безопасен для конкурентного использования. Нулевое значение не готово
// к работе: используйте NewBroker.
type Broker struct {
	mu       sync.Mutex
	capacity int
	streams  map[string]*stream
	closed   bool
}

// stream — состояние одного stream: ring buffer событий и подписчики.
type stream struct {
	ring   []Event
	head   int // индекс самого старого события, когда ring заполнен
	nextID uint64
	subs   map[*subscriber]struct{}
}

// subscriber — подписка одного HTTP-клиента. Наличие в stream.subs под b.mu
// определяет, открыт ли канал; закрытие канала и удаление из карты происходят
// вместе.
type subscriber struct {
	ch chan Event
}

// NewBroker создаёт брокер с ring buffer на capacity событий на каждый stream.
// Значение capacity <= 0 заменяется на 64.
func NewBroker(capacity int) *Broker {
	if capacity <= 0 {
		capacity = defaultBrokerCapacity
	}
	return &Broker{
		capacity: capacity,
		streams:  make(map[string]*stream),
	}
}

// Publish публикует событие в stream.
//
// Если ev.ID пуст, назначается монотонный ID в пределах stream (1, 2, ...).
// Явный числовой ID, больший счётчика, поднимает счётчик, поэтому генератор
// остаётся монотонным и не выдаёт дубликаты. Data копируется: вызывающий может
// переиспользовать буфер сразу после возврата.
//
// События, не проходящие проверку sse.Writer (CR/LF в ID/Name, превышение
// лимитов длины), игнорируются: сигнатура Publish не возвращает ошибку. Для
// закрытого брокера Publish — no-op.
func (b *Broker) Publish(stream string, ev Event) {
	if err := ev.validate(); err != nil {
		return
	}
	ev.Data = append([]byte(nil), ev.Data...)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}

	st := b.streamLocked(stream)
	st.nextID++
	if ev.ID == "" {
		ev.ID = strconv.FormatUint(st.nextID, 10)
	} else if n, err := strconv.ParseUint(ev.ID, 10, 64); err == nil && n > st.nextID {
		st.nextID = n
	}
	st.push(ev)

	for sub := range st.subs {
		select {
		case sub.ch <- ev:
		default:
			// Медленный клиент: рвём подписку, клиент переподключится с
			// Last-Event-ID и доберёт пропущенное из истории.
			b.unsubscribeLocked(st, sub)
		}
	}
}

// Handler возвращает web-хендлер SSE-потока stream: func(context.Context) error.
//
// Last-Event-ID берётся из одноимённого заголовка, иначе из query-параметра
// last_event_id (алиас lastEventId). Заголовок имеет приоритет. Событие с
// точным Last-Event-ID ищется в буфере; клиенту досылаются только более новые
// события. Если ID не найден и он числовой, отдаются события с большим числовым
// ID; если ID нечисловой — весь доступный буфер (at-least-once, возможны
// дубликаты, но не пропуски).
//
// Без Last-Event-ID поток начинается только с новых событий: клиент,
// подключившийся впервые, не получает историю. Чтобы получить весь буфер,
// клиент передаёт Last-Event-ID: 0.
//
// Хендлер пишет через Stream (Content-Type text/event-stream) и отписывается
// при отмене контекста запроса, закрытии брокера или переполнении очереди
// подписчика. Для закрытого брокера возвращается ошибка 503 с ErrClosed.
func (b *Broker) Handler(stream string) any {
	return func(ctx context.Context) error {
		return b.serve(ctx, stream)
	}
}

// serve обслуживает одну подписку.
func (b *Broker) serve(ctx context.Context, stream string) error {
	req := web.Request(ctx)
	if req == nil {
		return web.StatusError(http.StatusInternalServerError, "sse: no request context")
	}

	backlog, sub, err := b.subscribe(stream, lastEventID(req))
	if err != nil {
		return err
	}
	defer b.unsubscribe(stream, sub)

	return Stream(ctx, func(ctx context.Context, w *Writer) error {
		for _, ev := range backlog {
			if err := w.Send(ev); err != nil {
				return err
			}
		}
		for {
			select {
			case <-ctx.Done():
				return nil
			case ev, ok := <-sub.ch:
				if !ok {
					return nil
				}
				if err := w.Send(ev); err != nil {
					return err
				}
			}
		}
	})
}

// lastEventID читает Last-Event-ID из заголовка, затем из query.
func lastEventID(req *http.Request) string {
	if id := strings.TrimSpace(req.Header.Get("Last-Event-ID")); id != "" {
		return id
	}
	query := req.URL.Query()
	if id := strings.TrimSpace(query.Get("last_event_id")); id != "" {
		return id
	}
	return strings.TrimSpace(query.Get("lastEventId"))
}

// subscribe создаёт подписку и снимок пропущенных событий одной критической
// секцией: события, опубликованные после снимка, попадут в канал подписчика,
// поэтому разрыва или переупорядочивания между backlog и live-потоком нет.
func (b *Broker) subscribe(stream, lastID string) ([]Event, *subscriber, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, b.closedError()
	}

	st := b.streamLocked(stream)
	sub := &subscriber{ch: make(chan Event, subscriberBuffer)}
	st.subs[sub] = struct{}{}
	return st.backlog(lastID), sub, nil
}

// unsubscribe отписывает подписчика. Повторный вызов безопасен.
func (b *Broker) unsubscribe(stream string, sub *subscriber) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.streams[stream]
	if st == nil {
		return
	}
	b.unsubscribeLocked(st, sub)
}

// unsubscribeLocked закрывает канал подписчика; вызывается под b.mu.
func (b *Broker) unsubscribeLocked(st *stream, sub *subscriber) {
	if _, ok := st.subs[sub]; !ok {
		return
	}
	delete(st.subs, sub)
	close(sub.ch)
}

// streamLocked возвращает stream, создавая его при необходимости; под b.mu.
func (b *Broker) streamLocked(name string) *stream {
	st := b.streams[name]
	if st == nil {
		st = &stream{
			ring: make([]Event, 0, b.capacity),
			subs: make(map[*subscriber]struct{}),
		}
		b.streams[name] = st
	}
	return st
}

// closedError — ошибка закрытого брокера: 503 для web-диспетчера и ErrClosed
// для errors.Is.
func (b *Broker) closedError() error {
	return &web.Error{
		Status:  http.StatusServiceUnavailable,
		Message: "sse: broker is closed",
		Err:     ErrClosed,
	}
}

// push добавляет событие в ring buffer, вытесняя самое старое.
func (st *stream) push(ev Event) {
	if len(st.ring) < cap(st.ring) {
		st.ring = append(st.ring, ev)
		return
	}
	st.ring[st.head] = ev
	st.head = (st.head + 1) % cap(st.ring)
}

// snapshot возвращает события в хронологическом порядке.
func (st *stream) snapshot() []Event {
	if len(st.ring) < cap(st.ring) {
		return append([]Event(nil), st.ring...)
	}
	out := make([]Event, 0, len(st.ring))
	out = append(out, st.ring[st.head:]...)
	out = append(out, st.ring[:st.head]...)
	return out
}

// backlog выбирает события, которые клиент пропустил после lastID.
func (st *stream) backlog(lastID string) []Event {
	if lastID == "" {
		return nil
	}
	events := st.snapshot()
	for i, ev := range events {
		if ev.ID == lastID {
			return append([]Event(nil), events[i+1:]...)
		}
	}

	last, err := strconv.ParseUint(lastID, 10, 64)
	if err != nil {
		// Нечисловой ID не найден в буфере: отдаём всё, что есть, — лучше
		// дубликат, чем пропуск.
		return events
	}
	var missed []Event
	for _, ev := range events {
		if n, err := strconv.ParseUint(ev.ID, 10, 64); err == nil && n > last {
			missed = append(missed, ev)
		}
	}
	return missed
}

// Shutdown закрывает брокер при остановке DI-контейнера.
func (b *Broker) Shutdown(context.Context) error { return b.Close() }

// Close закрывает брокер: активные потоки завершаются (их подписки
// закрываются), история очищается, Publish становится no-op, а Handler
// возвращает ErrClosed. Повторный вызов безопасен и возвращает nil.
func (b *Broker) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	for name, st := range b.streams {
		for sub := range st.subs {
			close(sub.ch)
		}
		st.subs = nil
		delete(b.streams, name)
	}
	return nil
}
