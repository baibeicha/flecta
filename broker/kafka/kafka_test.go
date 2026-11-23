package kafka

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
	"github.com/twmb/franz-go/pkg/kfake"
)

// testBrokers возвращает адреса брокеров и функцию создания топика.
//
// По умолчанию поднимается in-memory кластер kfake. Если задан
// FLECTA_TEST_KAFKA_BROKERS (через запятую), используется внешний кластер:
// топики в нём должны существовать заранее или создаваться брокером
// автоматически (kfake автосоздание не включает).
func testBrokers(t *testing.T) (addrs []string, ensureTopic func(topic string)) {
	t.Helper()

	if env := os.Getenv("FLECTA_TEST_KAFKA_BROKERS"); env != "" {
		for _, addr := range strings.Split(env, ",") {
			if addr = strings.TrimSpace(addr); addr != "" {
				addrs = append(addrs, addr)
			}
		}
		if len(addrs) == 0 {
			t.Fatal("FLECTA_TEST_KAFKA_BROKERS задан, но не содержит адресов")
		}
		return addrs, func(string) {}
	}

	cluster, err := kfake.NewCluster(kfake.NumBrokers(1))
	if err != nil {
		t.Fatalf("kfake: %v", err)
	}
	t.Cleanup(cluster.Close)

	return cluster.ListenAddrs(), func(topic string) {
		if err := cluster.CreateTopic(topic, 1, nil); err != nil {
			t.Fatalf("kfake: создать топик %q: %v", topic, err)
		}
	}
}

// newTestBroker создаёт брокера и закрывает его по завершении теста.
func newTestBroker(t *testing.T, addrs []string) *Broker {
	t.Helper()
	b, err := New(&Section{AllowPlaintext: true, Brokers: addrs, ClientID: "flecta-test", Group: "flecta-test"})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

// testContext возвращает контекст с таймаутом на тест.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// TestPublishSubscribe проверяет доставку ключа, тела и заголовков.
func TestPublishSubscribe(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	ensureTopic("events")
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	got := make(chan broker.Message, 8)
	sub, err := b.Subscribe(ctx, "events", "g-events", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	want := []broker.Message{
		{Topic: "events", Key: "k1", Body: []byte("one"), Headers: map[string]string{"x": "1"}},
		{Topic: "events", Key: "k2", Body: []byte("two"), Headers: map[string]string{"x": "2"}},
		{Topic: "events", Key: "k3", Body: []byte("three")},
	}
	if err := b.Publish(ctx, want...); err != nil {
		t.Fatalf("publish: %v", err)
	}

	for i, w := range want {
		select {
		case m := <-got:
			if m.Topic != w.Topic {
				t.Fatalf("message %d: topic = %q, want %q", i, m.Topic, w.Topic)
			}
			if m.Key != w.Key {
				t.Fatalf("message %d: key = %q, want %q", i, m.Key, w.Key)
			}
			if string(m.Body) != string(w.Body) {
				t.Fatalf("message %d: body = %q, want %q", i, m.Body, w.Body)
			}
			for k, v := range w.Headers {
				if m.Headers[k] != v {
					t.Fatalf("message %d: header %q = %q, want %q", i, k, m.Headers[k], v)
				}
			}
		case <-ctx.Done():
			t.Fatalf("message %d: timeout", i)
		}
	}
}

// TestSubscribeReadsFromStart проверяет, что подписка читает историю топика:
// у новой группы нет закоммиченных смещений, а драйвер сбрасывает их в начало.
func TestSubscribeReadsFromStart(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	const topic = "history"
	ensureTopic(topic)
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	if err := b.Publish(ctx,
		broker.Message{Topic: topic, Body: []byte("first")},
		broker.Message{Topic: topic, Body: []byte("second")},
	); err != nil {
		t.Fatalf("publish: %v", err)
	}

	got := make(chan broker.Message, 4)
	sub, err := b.Subscribe(ctx, topic, "g-history", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	for _, want := range []string{"first", "second"} {
		m := nextMessage(t, ctx, got, want)
		if string(m.Body) != want {
			t.Fatalf("body = %q, want %q", m.Body, want)
		}
	}
}

// TestSubscribeDefaultGroup проверяет, что пустая группа заменяется группой
// из секции.
func TestSubscribeDefaultGroup(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	ensureTopic("grouped")
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	sub, err := b.Subscribe(ctx, "grouped", "", func(context.Context, broker.Message) error { return nil })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	if got := sub.(*subscription).group; got != "flecta-test" {
		t.Fatalf("group = %q, want %q", got, "flecta-test")
	}
}

// TestRetryThenSuccess проверяет, что ошибка хендлера возвращает сообщение в
// тот же хендлер через retry-топик с увеличенным flecta-attempt.
func TestRetryThenSuccess(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	const topic = "retry"
	ensureTopic(topic)
	ensureTopic(topic + ".retry")
	ensureTopic(topic + ".dlq")
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	seen := make(chan broker.Message, 8)
	handler := func(_ context.Context, m broker.Message) error {
		seen <- m
		if m.Attempt == 0 {
			return errors.New("временная ошибка")
		}
		return nil
	}
	sub, err := b.Subscribe(ctx, topic, "g-retry", handler,
		broker.MaxRetries(2), broker.RetryDelay(20*time.Millisecond))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	if err := b.Publish(ctx, broker.Message{Topic: topic, Key: "k", Body: []byte("payload")}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	first := nextMessage(t, ctx, seen, "первая доставка")
	if first.Attempt != 0 {
		t.Fatalf("первая попытка = %d, want 0", first.Attempt)
	}

	second := nextMessage(t, ctx, seen, "повтор")
	if second.Attempt != 1 {
		t.Fatalf("повтор: attempt = %d, want 1", second.Attempt)
	}
	if got := second.Headers[broker.HeaderAttempt]; got != "1" {
		t.Fatalf("повтор: %s = %q, want %q", broker.HeaderAttempt, got, "1")
	}
	if got := second.Headers[broker.HeaderTopic]; got != topic {
		t.Fatalf("повтор: %s = %q, want %q", broker.HeaderTopic, got, topic)
	}
	if second.Topic != topic+".retry" {
		t.Fatalf("повтор: topic = %q, want %q", second.Topic, topic+".retry")
	}
	if second.Key != "k" || string(second.Body) != "payload" {
		t.Fatalf("повтор: key/body = %q/%q", second.Key, second.Body)
	}

	select {
	case m := <-seen:
		t.Fatalf("лишняя доставка: attempt %d", m.Attempt)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestDLQAfterRetries проверяет DLQ после исчерпания повторов, заголовки
// flecta-error/flecta-original-topic и коммит исходного сообщения.
func TestDLQAfterRetries(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	const (
		topic   = "dlq"
		group   = "g-dlq-main"
		dlqName = topic + ".dlq"
	)
	ensureTopic(topic)
	ensureTopic(topic + ".retry")
	ensureTopic(dlqName)
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	dlq := make(chan broker.Message, 4)
	dlqSub, err := b.Subscribe(ctx, dlqName, "g-dlq-reader", func(_ context.Context, m broker.Message) error {
		dlq <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe dlq: %v", err)
	}
	defer func() { _ = dlqSub.Close() }()

	var calls atomic.Int32
	mainSub, err := b.Subscribe(ctx, topic, group, func(context.Context, broker.Message) error {
		calls.Add(1)
		return errors.New("boom")
	}, broker.MaxRetries(2), broker.RetryDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if err := b.Publish(ctx, broker.Message{Topic: topic, Key: "k", Body: []byte("bad")}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	dead := nextMessage(t, ctx, dlq, "DLQ")
	if got := dead.Headers[broker.HeaderErrorCode]; got != "error" {
		t.Fatalf("%s = %q, want %q", broker.HeaderErrorCode, got, "error")
	}
	if got := dead.Headers[broker.HeaderTopic]; got != topic {
		t.Fatalf("%s = %q, want %q", broker.HeaderTopic, got, topic)
	}
	if got := dead.Headers[broker.HeaderAttempt]; got != "2" {
		t.Fatalf("%s = %q, want %q", broker.HeaderAttempt, got, "2")
	}
	if dead.Key != "k" || string(dead.Body) != "bad" {
		t.Fatalf("DLQ: key/body = %q/%q", dead.Key, dead.Body)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("вызовов хендлера = %d, want 3", n)
	}

	// Исходное сообщение должно быть закоммичено: новая подписка с той же
	// группой не получает его повторно. Проверяем это маркерным сообщением:
	// если бы коммита не было, потребитель начал бы с offset 0 и первым
	// получил «bad».
	if err := mainSub.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	replayed := make(chan broker.Message, 4)
	again, err := b.Subscribe(ctx, topic, group, func(_ context.Context, m broker.Message) error {
		replayed <- m
		return nil
	})
	if err != nil {
		t.Fatalf("resubscribe: %v", err)
	}
	defer func() { _ = again.Close() }()

	if err := b.Publish(ctx, broker.Message{Topic: topic, Key: "k", Body: []byte("marker")}); err != nil {
		t.Fatalf("publish marker: %v", err)
	}
	marker := nextMessage(t, ctx, replayed, "маркер после коммита")
	if string(marker.Body) != "marker" {
		t.Fatalf("вместо маркера получено %q: исходное сообщение не закоммичено", marker.Body)
	}
}

// TestWorkersHandleConcurrently проверяет конкурентную обработку при
// Workers > 1.
func TestWorkersHandleConcurrently(t *testing.T) {
	addrs, ensureTopic := testBrokers(t)
	const topic = "parallel"
	ensureTopic(topic)
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	const messages = 8
	var (
		inflight  atomic.Int32
		peak      atomic.Int32
		processed atomic.Int32
		doneOnce  sync.Once
	)
	done := make(chan struct{})
	handler := func(context.Context, broker.Message) error {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		if processed.Add(1) == messages {
			doneOnce.Do(func() { close(done) })
		}
		return nil
	}

	sub, err := b.Subscribe(ctx, topic, "g-parallel", handler, broker.Workers(4))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	msgs := make([]broker.Message, messages)
	for i := range msgs {
		msgs[i] = broker.Message{Topic: topic, Key: "k", Body: []byte{byte(i)}}
	}
	if err := b.Publish(ctx, msgs...); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("обработано %d из %d сообщений", processed.Load(), messages)
	}
	if got := peak.Load(); got < 2 {
		t.Fatalf("пик конкурентности = %d, want >= 2", got)
	}
}

// TestCloseIdempotent проверяет идемпотентное закрытие и отказ операций после
// него.
func TestCloseIdempotent(t *testing.T) {
	addrs, _ := testBrokers(t)
	b, err := New(&Section{AllowPlaintext: true, Brokers: addrs})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx := testContext(t)

	if err := b.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatalf("повторный close: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "x"}); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("publish после close: %v, want %v", err, broker.ErrClosed)
	}
	if _, err := b.Subscribe(ctx, "x", "", func(context.Context, broker.Message) error { return nil }); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("subscribe после close: %v, want %v", err, broker.ErrClosed)
	}
}

// TestSubscribeValidation проверяет ошибки аргументов подписки.
func TestSubscribeValidation(t *testing.T) {
	addrs, _ := testBrokers(t)
	b := newTestBroker(t, addrs)
	ctx := testContext(t)

	if _, err := b.Subscribe(ctx, "t", "", nil); err == nil {
		t.Fatal("nil handler прошёл без ошибки")
	}
	if _, err := b.Subscribe(ctx, "", "", func(context.Context, broker.Message) error { return nil }); err == nil {
		t.Fatal("пустой топик прошёл без ошибки")
	}
}

// nextMessage ждёт сообщение из канала или падает по таймауту контекста.
func nextMessage(t *testing.T, ctx context.Context, ch <-chan broker.Message, what string) broker.Message {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-ctx.Done():
		t.Fatalf("%s: timeout", what)
		return broker.Message{}
	}
}
