package rabbitmq

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"

	amqp "github.com/rabbitmq/amqp091-go"
)

// ─── обработка доставок без RabbitMQ (fake-брокер и fake-подтверждения) ──

// fakeAck считает подтверждения доставки.
type fakeAck struct {
	acks     int
	nacks    int
	requeued bool
}

func (f *fakeAck) Ack(uint64, bool) error { f.acks++; return nil }

func (f *fakeAck) Nack(_ uint64, _ bool, requeue bool) error {
	f.nacks++
	f.requeued = requeue
	return nil
}

func (f *fakeAck) Reject(uint64, bool) error { return nil }

// fakeBroker запоминает публикации и отложенные callbacks подписки.
type fakeBroker struct {
	published  []broker.Message // повторы в основной exchange
	dead       []broker.Message // DLQ в DLX
	publishErr error
	afterErr   error
	delays     []time.Duration
	pending    []func()
	forgotten  []*Subscription
}

func (f *fakeBroker) publishInternal(m broker.Message) error {
	if f.publishErr != nil {
		return f.publishErr
	}
	f.published = append(f.published, m)
	return nil
}

func (f *fakeBroker) publishDeadLetter(m broker.Message) error {
	if f.publishErr != nil {
		return f.publishErr
	}
	f.dead = append(f.dead, m)
	return nil
}

func (f *fakeBroker) after(delay time.Duration, fn func()) error {
	if f.afterErr != nil {
		return f.afterErr
	}
	f.delays = append(f.delays, delay)
	f.pending = append(f.pending, fn)
	return nil
}

func (f *fakeBroker) forget(s *Subscription) { f.forgotten = append(f.forgotten, s) }

// fire выполняет отложенные callbacks — так проверяется повтор с задержкой.
func (f *fakeBroker) fire() {
	for _, fn := range f.pending {
		fn()
	}
	f.pending = nil
}

// testSubscription собирает подписку с заданными опциями и обработчиком.
func testSubscription(b *fakeBroker, h broker.Handler, opts broker.SubOptions, dlq string) *Subscription {
	return &Subscription{
		b:     b,
		queue: "flecta.orders.worker",
		topic: "orders",
		dlq:   dlq,
		opts:  opts,
		h:     h,
		ctx:   context.Background(),
	}
}

// testDelivery — доставка, подтверждения которой считает fakeAck.
func testDelivery(ack *fakeAck, headers amqp.Table) amqp.Delivery {
	return amqp.Delivery{
		Acknowledger: ack,
		DeliveryTag:  1,
		RoutingKey:   "orders",
		Headers:      headers,
		Body:         []byte("payload"),
	}
}

func failHandler(context.Context, broker.Message) error { return errors.New("boom") }

func TestHandleSuccess(t *testing.T) {
	b := &fakeBroker{}
	ack := &fakeAck{}
	s := testSubscription(b, func(context.Context, broker.Message) error { return nil },
		broker.SubOptions{MaxRetries: 3, RetryDelay: time.Second}, "orders.dlq")

	s.handle(testDelivery(ack, nil))

	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if len(b.published) != 0 {
		t.Fatalf("published = %v, want nothing", b.published)
	}
}

func TestHandleRetryImmediate(t *testing.T) {
	// Нулевая задержка: повтор публикуется сразу, исходное подтверждается.
	b := &fakeBroker{}
	ack := &fakeAck{}
	var seen broker.Message
	s := testSubscription(b, func(_ context.Context, m broker.Message) error {
		seen = m
		return errors.New("boom")
	}, broker.SubOptions{MaxRetries: 3}, "orders.dlq")

	s.handle(testDelivery(ack, amqp.Table{broker.HeaderKey: "order-1"}))

	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if seen.Attempt != 0 {
		t.Fatalf("handler attempt = %d, want 0", seen.Attempt)
	}
	if len(b.published) != 1 {
		t.Fatalf("published = %d messages, want 1", len(b.published))
	}
	next := b.published[0]
	if next.Topic != "orders" {
		t.Errorf("Topic = %q, want orders", next.Topic)
	}
	if next.Attempt != 1 {
		t.Errorf("Attempt = %d, want 1", next.Attempt)
	}
	if next.Headers[broker.HeaderAttempt] != "1" {
		t.Errorf("%s = %q, want 1", broker.HeaderAttempt, next.Headers[broker.HeaderAttempt])
	}
	if next.Key != "order-1" {
		t.Errorf("Key = %q, want order-1", next.Key)
	}
	if string(next.Body) != "payload" {
		t.Errorf("Body = %q, want payload", next.Body)
	}
}

func TestHandleRetryDelayed(t *testing.T) {
	// Ненулевая задержка: публикация откладывается, исходное подтверждается
	// сразу, чтобы не держать prefetch.
	b := &fakeBroker{}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler,
		broker.SubOptions{MaxRetries: 3, RetryDelay: 250 * time.Millisecond}, "orders.dlq")

	s.handle(testDelivery(ack, nil))

	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if len(b.published) != 0 {
		t.Fatalf("publish must be delayed, got %d", len(b.published))
	}
	if len(b.delays) != 1 || b.delays[0] != 250*time.Millisecond {
		t.Fatalf("delays = %v, want [250ms]", b.delays)
	}

	b.fire()
	if len(b.published) != 1 {
		t.Fatalf("published = %d after delay, want 1", len(b.published))
	}
	if got := b.published[0].Attempt; got != 1 {
		t.Errorf("delayed Attempt = %d, want 1", got)
	}
}

func TestHandleAttemptsExhausted(t *testing.T) {
	// Attempt == MaxRetries: повторов больше нет, сообщение уходит в DLQ.
	b := &fakeBroker{}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler,
		broker.SubOptions{MaxRetries: 2}, "orders.dlq")

	s.handle(testDelivery(ack, amqp.Table{broker.HeaderAttempt: "2", broker.HeaderKey: "order-1"}))

	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if len(b.dead) != 1 {
		t.Fatalf("dead = %d messages, want 1", len(b.dead))
	}
	if len(b.published) != 0 {
		t.Fatalf("retries = %d, want 0", len(b.published))
	}
	dlq := b.dead[0]
	if dlq.Topic != "orders.dlq" {
		t.Errorf("Topic = %q, want orders.dlq", dlq.Topic)
	}
	if dlq.Headers[broker.HeaderTopic] != "orders" {
		t.Errorf("%s = %q, want orders", broker.HeaderTopic, dlq.Headers[broker.HeaderTopic])
	}
	if dlq.Headers[broker.HeaderErrorCode] != "error" {
		t.Errorf("%s = %q, want error", broker.HeaderErrorCode, dlq.Headers[broker.HeaderErrorCode])
	}
	if got := dlq.Headers[broker.HeaderError]; got == "" || strings.Contains(got, "boom") {
		t.Errorf("%s = %q, want короткий тип ошибки без текста", broker.HeaderError, got)
	}
	if dlq.Headers[broker.HeaderAttempt] != "2" {
		t.Errorf("%s = %q, want 2", broker.HeaderAttempt, dlq.Headers[broker.HeaderAttempt])
	}
	if dlq.Key != "order-1" {
		t.Errorf("Key = %q, want order-1", dlq.Key)
	}
}

func TestHandlePublishErrors(t *testing.T) {
	tests := []struct {
		name  string
		opts  broker.SubOptions
		heads amqp.Table
	}{
		{
			name: "retry publish failed",
			opts: broker.SubOptions{MaxRetries: 3},
		},
		{
			name:  "dlq publish failed",
			opts:  broker.SubOptions{MaxRetries: 0},
			heads: amqp.Table{broker.HeaderAttempt: "1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Публикация не удалась — исходное сообщение возвращается в
			// очередь, а не подтверждается.
			b := &fakeBroker{publishErr: errors.New("connection lost")}
			ack := &fakeAck{}
			s := testSubscription(b, failHandler, tt.opts, "orders.dlq")

			s.handle(testDelivery(ack, tt.heads))

			if ack.nacks != 1 || !ack.requeued {
				t.Fatalf("acks = %d, nacks = %d, requeued = %v, want nack+requeue", ack.acks, ack.nacks, ack.requeued)
			}
			if ack.acks != 0 {
				t.Fatalf("acks = %d, want 0", ack.acks)
			}
		})
	}
}

func TestHandleDelayedRetryPublishError(t *testing.T) {
	// Исходное сообщение уже подтверждено, когда отложенная публикация
	// падает: вернуть его в очередь нельзя, остаётся только лог. Проверяем,
	// что драйвер не подтверждает и не возвращает сообщение дважды.
	b := &fakeBroker{publishErr: errors.New("connection lost")}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler,
		broker.SubOptions{MaxRetries: 3, RetryDelay: time.Second}, "orders.dlq")

	s.handle(testDelivery(ack, nil))
	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}

	b.fire()
	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("after failed republish: acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if len(b.published) != 0 {
		t.Fatalf("published = %d, want 0", len(b.published))
	}
}

func TestHandleRetryScheduleError(t *testing.T) {
	// Брокер закрывается и не планирует повтор — сообщение возвращается в
	// очередь.
	b := &fakeBroker{afterErr: broker.ErrClosed}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler,
		broker.SubOptions{MaxRetries: 3, RetryDelay: time.Second}, "orders.dlq")

	s.handle(testDelivery(ack, nil))

	if ack.nacks != 1 || !ack.requeued {
		t.Fatalf("acks = %d, nacks = %d, requeued = %v, want nack+requeue", ack.acks, ack.nacks, ack.requeued)
	}
	if ack.acks != 0 {
		t.Fatalf("acks = %d, want 0", ack.acks)
	}
	if len(b.published) != 0 {
		t.Fatalf("published = %d, want 0", len(b.published))
	}
}

func TestHandleCustomDLQTopic(t *testing.T) {
	b := &fakeBroker{}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler, broker.SubOptions{MaxRetries: 0}, "dead.orders")

	s.handle(testDelivery(ack, nil))

	if len(b.dead) != 1 || b.dead[0].Topic != "dead.orders" {
		t.Fatalf("dead = %+v, want dead.orders", b.dead)
	}
	if b.dead[0].Headers[broker.HeaderTopic] != "orders" {
		t.Errorf("original topic = %q", b.dead[0].Headers[broker.HeaderTopic])
	}
}

func TestTrustedAttempt(t *testing.T) {
	tests := []struct {
		name    string
		attempt int
		max     int
		want    int
	}{
		{name: "zero", attempt: 0, max: 3, want: 0},
		{name: "negative", attempt: -1, max: 3, want: 0},
		{name: "within max", attempt: 2, max: 3, want: 2},
		{name: "at max", attempt: 3, max: 3, want: 3},
		{name: "above max ignored", attempt: 99, max: 3, want: 0},
		{name: "above zero max ignored", attempt: 1, max: 0, want: 0},
		{name: "negative max", attempt: 1, max: -1, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := trustedAttempt(tt.attempt, tt.max, "orders"); got != tt.want {
				t.Fatalf("trustedAttempt(%d, %d) = %d, want %d", tt.attempt, tt.max, got, tt.want)
			}
		})
	}
}

func TestHandleIgnoresForgedAttempt(t *testing.T) {
	// Издатель поставил flecta-attempt=99, чтобы обойти повторы: драйвер
	// обязан его проигнорировать и обработать сообщение как первое.
	b := &fakeBroker{}
	ack := &fakeAck{}
	var seen broker.Message
	s := testSubscription(b, func(_ context.Context, m broker.Message) error {
		seen = m
		return errors.New("boom")
	}, broker.SubOptions{MaxRetries: 3}, "orders.dlq")

	s.handle(testDelivery(ack, amqp.Table{broker.HeaderAttempt: "99"}))

	if seen.Attempt != 0 {
		t.Fatalf("handler attempt = %d, want 0", seen.Attempt)
	}
	if len(b.dead) != 0 {
		t.Fatalf("dead = %d, spyed attempt must not skip retries", len(b.dead))
	}
	if len(b.published) != 1 || b.published[0].Attempt != 1 {
		t.Fatalf("retry = %+v, want one retry with attempt 1", b.published)
	}
	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
}

func TestHandleDLQTopicFailureIsIncident(t *testing.T) {
	// Подписка на DLQ-топик не имеет собственного DLQ (каскад запрещён):
	// провал обработчика подтверждается и не создаёт новых сообщений.
	b := &fakeBroker{}
	ack := &fakeAck{}
	s := testSubscription(b, failHandler, broker.SubOptions{MaxRetries: 0}, "")

	s.handle(testDelivery(ack, amqp.Table{broker.HeaderAttempt: "5"}))

	if ack.acks != 1 || ack.nacks != 0 {
		t.Fatalf("acks = %d, nacks = %d, want 1/0", ack.acks, ack.nacks)
	}
	if len(b.dead) != 0 || len(b.published) != 0 {
		t.Fatalf("DLQ-топик не должен порождать публикации: dead=%v published=%v", b.dead, b.published)
	}
}
