package events_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/broker/events"
	flectaEvents "github.com/baibeicha/flecta/events"
)

// order — событие шины и тело сообщения брокера.
type order struct {
	ID    string `json:"id"`
	Total int    `json:"total"`
}

// newBus создаёт шину и останавливает её в Cleanup.
func newBus(t *testing.T) *flectaEvents.Bus {
	t.Helper()
	bus := flectaEvents.New()
	t.Cleanup(func() { _ = bus.Shutdown(context.Background()) })
	return bus
}

// newMemory создаёт in-memory брокер и закрывает его в Cleanup.
func newMemory(t *testing.T) *broker.Memory {
	t.Helper()
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(context.Background()) })
	return mem
}

// memoryBroker адаптирует *broker.Memory к broker.Broker: метод Subscribe у
// Memory возвращает *MemorySubscription, поэтому интерфейс он не выполняет.
// Драйверы kafka/nats/rabbitmq возвращают broker.Subscription и адаптера не
// требуют.
type memoryBroker struct{ mem *broker.Memory }

var _ broker.Broker = memoryBroker{}

func (m memoryBroker) Publish(ctx context.Context, msgs ...broker.Message) error {
	return m.mem.Publish(ctx, msgs...)
}

func (m memoryBroker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error) {
	return m.mem.Subscribe(ctx, topic, group, h, opts...)
}

func (m memoryBroker) Close(ctx context.Context) error { return m.mem.Close(ctx) }

// receive ждёт значение из канала.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: значение не пришло за 2s", what)
	}
	var zero T
	return zero
}

// expectNoValue проверяет, что за паузу в канал ничего не пришло.
func expectNoValue[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: неожиданное значение %+v", what, v)
	case <-time.After(100 * time.Millisecond):
	}
}

// noError проверяет, что в канал ошибок ничего не попало. Годится только для
// синхронного пути: ToBroker репортит ошибку в горутине bus.Publish.
func noError(t *testing.T, errs <-chan error) {
	t.Helper()
	select {
	case err := <-errs:
		t.Fatalf("неожиданная ошибка: %v", err)
	default:
	}
}

// drainCount вычитывает канал без блокировки и возвращает число значений.
func drainCount[T any](ch chan T) int {
	n := 0
	for {
		select {
		case <-ch:
			n++
		default:
			return n
		}
	}
}

// TestToBrokerPublishesJSON проверяет основной путь: событие шины становится
// JSON-сообщением брокера с топиком, content-type и временем.
func TestToBrokerPublishesJSON(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()

	errs := make(chan error, 1)
	cancel, err := events.ToBroker[order](ctx, bus, mem, "orders", events.WithErrors(errs))
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}
	defer cancel()

	want := order{ID: "o-1", Total: 42}
	if err := bus.Publish(ctx, want); err != nil {
		t.Fatalf("bus publish: %v", err)
	}

	msg := receive(t, got, "сообщение брокера")
	if msg.Topic != "orders" {
		t.Fatalf("topic = %q, want %q", msg.Topic, "orders")
	}
	if msg.Key != "" {
		t.Fatalf("key = %q, want empty", msg.Key)
	}
	if ct := msg.Headers["content-type"]; ct != "application/json" {
		t.Fatalf("content-type = %q, want application/json", ct)
	}
	if msg.Timestamp.IsZero() {
		t.Fatal("timestamp is zero")
	}
	var decoded order
	if err := jsonv2.Unmarshal(msg.Body, &decoded); err != nil {
		t.Fatalf("unmarshal body %q: %v", msg.Body, err)
	}
	if decoded != want {
		t.Fatalf("body = %+v, want %+v", decoded, want)
	}
	noError(t, errs)
}

// TestToBrokerKeyAndHeaders проверяет WithKey и WithHeaders, включая
// переопределение content-type.
func TestToBrokerKeyAndHeaders(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()

	cancel, err := events.ToBroker[order](ctx, bus, mem, "orders",
		events.WithKey(func(v any) string { return v.(order).ID }),
		events.WithHeaders(func(v any) map[string]string {
			return map[string]string{
				"x-tenant":     "acme-" + v.(order).ID,
				"content-type": "application/cloudevents+json",
			}
		}),
	)
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}
	defer cancel()

	if err := bus.Publish(ctx, order{ID: "o-7", Total: 1}); err != nil {
		t.Fatalf("bus publish: %v", err)
	}

	msg := receive(t, got, "сообщение брокера")
	if msg.Key != "o-7" {
		t.Fatalf("key = %q, want %q", msg.Key, "o-7")
	}
	if h := msg.Headers["x-tenant"]; h != "acme-o-7" {
		t.Fatalf("x-tenant = %q, want %q", h, "acme-o-7")
	}
	if ct := msg.Headers["content-type"]; ct != "application/cloudevents+json" {
		t.Fatalf("content-type = %q, want override", ct)
	}
}

// TestToBrokerCancelUnsubscribes проверяет, что cancel снимает мост и
// идемпотентен.
func TestToBrokerCancelUnsubscribes(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan broker.Message, 2)
	sub, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()

	cancel, err := events.ToBroker[order](ctx, bus, mem, "orders")
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}

	if err := bus.Publish(ctx, order{ID: "before"}); err != nil {
		t.Fatalf("bus publish: %v", err)
	}
	receive(t, got, "сообщение до отмены")

	cancel()
	cancel() // идемпотентность

	if err := bus.Publish(ctx, order{ID: "after"}); err != nil {
		t.Fatalf("bus publish после отмены: %v", err)
	}
	expectNoValue(t, got, "сообщение после отмены")
}

// TestToBrokerContextCancel проверяет, что отмена ctx снимает подписку моста.
func TestToBrokerContextCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		bus := newBus(t)
		mem := newMemory(t)

		seen := make(chan struct{}, 4)
		sub, err := mem.Subscribe(ctx, "orders", "g", func(context.Context, broker.Message) error {
			seen <- struct{}{}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sub.Close() }()

		bridgeCtx, cancelBridge := context.WithCancel(ctx)
		defer cancelBridge()

		cancel, err := events.ToBroker[order](bridgeCtx, bus, mem, "orders")
		if err != nil {
			t.Fatalf("to broker: %v", err)
		}
		defer cancel()

		if err := bus.Publish(ctx, order{ID: "before"}); err != nil {
			t.Fatalf("bus publish: %v", err)
		}
		synctest.Wait() // сообщение доходит до подписки memory
		if n := drainCount(seen); n != 1 {
			t.Fatalf("до отмены ctx: %d сообщений, want 1", n)
		}

		cancelBridge()
		synctest.Wait() // AfterFunc снимает подписку моста

		if err := bus.Publish(ctx, order{ID: "after"}); err != nil {
			t.Fatalf("bus publish после отмены ctx: %v", err)
		}
		synctest.Wait()
		if n := drainCount(seen); n != 0 {
			t.Fatalf("после отмены ctx: %d сообщений, want 0", n)
		}
	})
}

// TestToBrokerAsyncDelivery проверяет WithBusOptions: Async переводит
// доставку в пул шины.
func TestToBrokerAsyncDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		bus := flectaEvents.New()
		defer func() { _ = bus.Shutdown(ctx) }()
		mem := broker.NewMemory()
		defer func() { _ = mem.Close(ctx) }()

		got := make(chan broker.Message, 1)
		sub, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
			got <- m
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sub.Close() }()

		cancel, err := events.ToBroker[order](ctx, bus, mem, "orders", events.WithBusOptions(flectaEvents.Async()))
		if err != nil {
			t.Fatalf("to broker: %v", err)
		}
		defer cancel()

		if err := bus.Publish(ctx, order{ID: "o-async"}); err != nil {
			t.Fatalf("bus publish: %v", err)
		}
		synctest.Wait() // воркер шины и подписка memory обработали событие

		select {
		case msg := <-got:
			if msg.Topic != "orders" {
				t.Fatalf("topic = %q, want %q", msg.Topic, "orders")
			}
		default:
			t.Fatal("async: сообщение не доставлено")
		}
	})
}

// TestToBrokerPublishError проверяет, что ошибка закрытого брокера не ломает
// публикацию в шине, а уходит в канал ошибок.
func TestToBrokerPublishError(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := broker.NewMemory()
	if err := mem.Close(ctx); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 1)
	cancel, err := events.ToBroker[order](ctx, bus, mem, "orders", events.WithErrors(errs))
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}
	defer cancel()

	if err := bus.Publish(ctx, order{ID: "o-1"}); err != nil {
		t.Fatalf("сбой брокера не должен ломать публикацию в шине: %v", err)
	}

	pubErr := receive(t, errs, "ошибка публикации")
	if !errors.Is(pubErr, broker.ErrClosed) {
		t.Fatalf("err = %v, want broker.ErrClosed", pubErr)
	}
	if !strings.Contains(pubErr.Error(), "orders") {
		t.Fatalf("err = %q, want топик в тексте", pubErr)
	}
}

// TestToBrokerErrorChannelDoesNotBlock проверяет, что переполненный канал
// ошибок не блокирует публикацию.
func TestToBrokerErrorChannelDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := broker.NewMemory()
	if err := mem.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Канал без буфера и без получателя: отправка обязана быть неблокирующей.
	errs := make(chan error)
	cancel, err := events.ToBroker[order](ctx, bus, mem, "orders",
		events.WithErrors(errs),
		events.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = bus.Publish(ctx, order{ID: "o-1"})
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("публикация заблокировалась на полном канале ошибок")
	}
}

// TestToBrokerEncodeError проверяет, что ошибка JSON-кодирования уходит в
// канал ошибок, а сообщение в брокер не публикуется.
func TestToBrokerEncodeError(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()

	errs := make(chan error, 1)
	cancel, err := events.ToBroker[chan int](ctx, bus, mem, "orders", events.WithErrors(errs))
	if err != nil {
		t.Fatalf("to broker: %v", err)
	}
	defer cancel()

	ch := make(chan int)
	if err := bus.Publish(ctx, ch); err != nil {
		t.Fatalf("ошибка кодирования не должна ломать публикацию в шине: %v", err)
	}
	if encErr := receive(t, errs, "ошибка кодирования"); encErr == nil {
		t.Fatal("want ошибку кодирования")
	}
	expectNoValue(t, got, "сообщение при ошибке кодирования")
}

// TestToBrokerValidation проверяет ошибки конфигурации.
func TestToBrokerValidation(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	if _, err := events.ToBroker[order](ctx, nil, mem, "orders"); err == nil {
		t.Fatal("nil bus: want error")
	}
	if _, err := events.ToBroker[order](ctx, bus, nil, "orders"); err == nil {
		t.Fatal("nil publisher: want error")
	}
	if _, err := events.ToBroker[order](ctx, bus, mem, ""); err == nil {
		t.Fatal("empty topic: want error")
	}

	closed := flectaEvents.New()
	if err := closed.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := events.ToBroker[order](ctx, closed, mem, "orders"); !errors.Is(err, flectaEvents.ErrClosed) {
		t.Fatalf("closed bus err = %v, want events.ErrClosed", err)
	}
}

// TestFromBrokerPublishesToBus проверяет, что сообщение брокера доходит до
// подписчика шины как событие T.
func TestFromBrokerPublishesToBus(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan order, 1)
	if _, err := bus.Subscribe(func(_ context.Context, o order) error {
		got <- o
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 1)
	sub, err := events.FromBroker[order](ctx, memoryBroker{mem: mem}, bus, "orders", "g", events.WithErrors(errs))
	if err != nil {
		t.Fatalf("from broker: %v", err)
	}
	defer func() { _ = sub.Close() }()

	want := order{ID: "o-9", Total: 7}
	body, err := jsonv2.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Publish(ctx, broker.Message{Topic: "orders", Body: body}); err != nil {
		t.Fatalf("publish в memory: %v", err)
	}

	if got := receive(t, got, "событие шины"); got != want {
		t.Fatalf("event = %+v, want %+v", got, want)
	}
	noError(t, errs)
}

// TestFromBrokerClose проверяет, что Close подписки останавливает доставку.
func TestFromBrokerClose(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	got := make(chan order, 1)
	if _, err := bus.Subscribe(func(_ context.Context, o order) error {
		got <- o
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sub, err := events.FromBroker[order](ctx, memoryBroker{mem: mem}, bus, "orders", "g")
	if err != nil {
		t.Fatalf("from broker: %v", err)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	body, err := jsonv2.Marshal(order{ID: "o-2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Publish(ctx, broker.Message{Topic: "orders", Body: body}); err != nil {
		t.Fatalf("publish в memory: %v", err)
	}
	expectNoValue(t, got, "событие после Close")
}

// TestFromBrokerBusError проверяет, что ошибка публикации в шину уходит в
// канал ошибок и обрабатывается политикой подписки (DLQ).
func TestFromBrokerBusError(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	const dlq = "orders-dlq"
	dead := make(chan broker.Message, 1)
	if _, err := mem.Subscribe(ctx, dlq, "dlq", func(_ context.Context, m broker.Message) error {
		dead <- m
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 4)
	sub, err := events.FromBroker[order](ctx, memoryBroker{mem: mem}, bus, "orders", "g",
		events.WithErrors(errs),
		events.WithSubscribeOptions(broker.MaxRetries(0), broker.WithDLQ(dlq)),
	)
	if err != nil {
		t.Fatalf("from broker: %v", err)
	}
	defer func() { _ = sub.Close() }()

	// Закрытая шина: публикация события невозможна.
	if err := bus.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	body, err := jsonv2.Marshal(order{ID: "o-3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Publish(ctx, broker.Message{Topic: "orders", Body: body}); err != nil {
		t.Fatalf("publish в memory: %v", err)
	}

	busErr := receive(t, errs, "ошибка публикации в шину")
	if !errors.Is(busErr, flectaEvents.ErrClosed) {
		t.Fatalf("err = %v, want events.ErrClosed", busErr)
	}

	msg := receive(t, dead, "DLQ-сообщение")
	if msg.Headers[broker.HeaderError] == "" {
		t.Fatalf("headers = %v, want %s", msg.Headers, broker.HeaderError)
	}
	if got := msg.Headers[broker.HeaderTopic]; got != "orders" {
		t.Fatalf("original topic = %q, want %q", got, "orders")
	}
}

// TestFromBrokerInvalidJSON проверяет, что битый JSON не превращается в
// событие шины, а уходит в DLQ.
func TestFromBrokerInvalidJSON(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)

	const (
		dlq  = "orders-dlq"
		body = "{not json"
	)
	dead := make(chan broker.Message, 1)
	if _, err := mem.Subscribe(ctx, dlq, "dlq", func(_ context.Context, m broker.Message) error {
		dead <- m
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got := make(chan order, 1)
	if _, err := bus.Subscribe(func(_ context.Context, o order) error {
		got <- o
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sub, err := events.FromBroker[order](ctx, memoryBroker{mem: mem}, bus, "orders", "g",
		events.WithSubscribeOptions(broker.MaxRetries(0), broker.WithDLQ(dlq)),
	)
	if err != nil {
		t.Fatalf("from broker: %v", err)
	}
	defer func() { _ = sub.Close() }()

	if err := mem.Publish(ctx, broker.Message{Topic: "orders", Body: []byte(body)}); err != nil {
		t.Fatalf("publish в memory: %v", err)
	}

	if msg := receive(t, dead, "DLQ после ошибки декодирования"); string(msg.Body) != body {
		t.Fatalf("dlq body = %q, want %q", msg.Body, body)
	}
	expectNoValue(t, got, "событие при битом JSON")
}

// TestFromBrokerValidation проверяет ошибки конфигурации.
func TestFromBrokerValidation(t *testing.T) {
	ctx := context.Background()
	bus := newBus(t)
	mem := newMemory(t)
	br := memoryBroker{mem: mem}

	if _, err := events.FromBroker[order](ctx, nil, bus, "orders", "g"); err == nil {
		t.Fatal("nil broker: want error")
	}
	if _, err := events.FromBroker[order](ctx, br, nil, "orders", "g"); err == nil {
		t.Fatal("nil bus: want error")
	}
	if _, err := events.FromBroker[order](ctx, br, bus, "", "g"); err == nil {
		t.Fatal("empty topic: want error")
	}

	closed := broker.NewMemory()
	if err := closed.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := events.FromBroker[order](ctx, memoryBroker{mem: closed}, bus, "orders", "g"); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("closed broker err = %v, want broker.ErrClosed", err)
	}
}
