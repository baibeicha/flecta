package rabbitmq

// Интеграционные тесты требуют живого RabbitMQ: адрес берётся из
// FLECTA_TEST_RABBITMQ_URL. Без переменной все тесты файла пропускаются, и
// сеть не трогается.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"
)

// ─── интеграционные тесты (FLECTA_TEST_RABBITMQ_URL) ─────────────────────

// urlEnv — переменная окружения с адресом тестового RabbitMQ. Если она не
// задана, интеграционные тесты пропускаются (t.Skip) и сеть не трогается.
const urlEnv = "FLECTA_TEST_RABBITMQ_URL"

// integrationBroker создаёт брокера с уникальными exchange и префиксом
// очередей (по имени теста и времени запуска), чтобы тесты не мешали друг
// другу на общем RabbitMQ.
func integrationBroker(t *testing.T) (*Broker, Section) {
	t.Helper()
	url := os.Getenv(urlEnv)
	if url == "" {
		t.Skipf("%s is not set: skipping RabbitMQ integration test", urlEnv)
	}
	id := uniqueID(t)
	cfg := Section{
		URL:          config.Secret(url),
		Exchange:     "flecta_test_" + id,
		ExchangeType: "topic",
		QueuePrefix:  "flecta_test_" + id + ".",
		DLQSuffix:    ".dlq",
		Retries:      1,
		RetryDelay:   100 * time.Millisecond,
		Prefetch:     8,
	}
	b, err := New(&cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b, cfg
}

// cleanup регистрирует закрытие брокера и удаление созданной тестом
// топологии: exchange'и и очереди в общем RabbitMQ не должны копиться.
func cleanup(t *testing.T, b *Broker, cfg Section, queues ...string) {
	t.Helper()
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
		dropTopology(t, cfg.URL.Reveal(), cfg.Exchange, queues...)
	})
}

// dropTopology удаляет очереди и exchange'и теста через отдельное соединение.
func dropTopology(t *testing.T, url, exchange string, queues ...string) {
	t.Helper()
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Logf("cleanup: dial: %v", err)
		return
	}
	defer func() { _ = conn.Close() }()
	ch, err := conn.Channel()
	if err != nil {
		t.Logf("cleanup: channel: %v", err)
		return
	}
	defer func() { _ = ch.Close() }()
	for _, q := range queues {
		if _, err := ch.QueueDelete(q, false, false, false); err != nil {
			t.Logf("cleanup: delete queue %q: %v", q, err)
		}
	}
	for _, ex := range []string{exchange, dlxName(exchange)} {
		if err := ch.ExchangeDelete(ex, false, false); err != nil {
			t.Logf("cleanup: delete exchange %q: %v", ex, err)
		}
	}
}

// uniqueID — суффикс из имени теста и времени: имена остаются читаемыми и
// уникальными между запусками.
func uniqueID(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, r := range strings.ToLower(t.Name()) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return fmt.Sprintf("%s_%d", b.String(), time.Now().UnixNano())
}

// recv ждёт сообщение от обработчика.
func recv(t *testing.T, ch <-chan broker.Message) broker.Message {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(15 * time.Second):
		t.Fatal("message was not delivered")
		return broker.Message{}
	}
}

// recvAttempt ждёт запись о попытке обработки.
func recvAttempt(t *testing.T, ch <-chan int) int {
	t.Helper()
	select {
	case n := <-ch:
		return n
	case <-time.After(15 * time.Second):
		t.Fatal("attempt was not recorded")
		return -1
	}
}

func TestIntegrationPublishSubscribe(t *testing.T) {
	b, cfg := integrationBroker(t)
	const topic, group = "orders.created", "billing"
	cleanup(t, b, cfg,
		queueName(cfg.QueuePrefix, topic, group),
		dlqQueueName(cfg.QueuePrefix, topic, cfg.DLQSuffix, ""),
	)

	got := make(chan broker.Message, 4)
	sub, err := b.Subscribe(context.Background(), topic, group, func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	}, broker.MaxRetries(2))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// JSON-хелпер ядра и обычная публикация должны работать одинаково.
	if err := broker.PublishJSON(ctx, b, topic, "order-1", map[string]int{"id": 1}); err != nil {
		t.Fatalf("PublishJSON: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{
		Topic:   topic,
		Key:     "order-2",
		Headers: map[string]string{"x-test": "two"},
		Body:    []byte("plain"),
		Attempt: 2,
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	first := recv(t, got)
	if first.Topic != topic {
		t.Errorf("Topic = %q, want %q", first.Topic, topic)
	}
	if first.Key != "order-1" {
		t.Errorf("Key = %q, want order-1", first.Key)
	}
	if first.Headers["content-type"] != "application/json" {
		t.Errorf("content-type = %q", first.Headers["content-type"])
	}
	if string(first.Body) != `{"id":1}` {
		t.Errorf("Body = %q", first.Body)
	}
	if first.Timestamp.IsZero() {
		t.Error("Timestamp must be set")
	}

	second := recv(t, got)
	if second.Key != "order-2" {
		t.Errorf("Key = %q, want order-2", second.Key)
	}
	if second.Headers["x-test"] != "two" {
		t.Errorf("x-test = %q", second.Headers["x-test"])
	}
	if second.Attempt != 2 {
		t.Errorf("Attempt = %d, want 2", second.Attempt)
	}
	if string(second.Body) != "plain" {
		t.Errorf("Body = %q", second.Body)
	}
}

func TestIntegrationRetry(t *testing.T) {
	b, cfg := integrationBroker(t)
	const topic, group = "retry.topic", "worker"
	cleanup(t, b, cfg,
		queueName(cfg.QueuePrefix, topic, group),
		dlqQueueName(cfg.QueuePrefix, topic, cfg.DLQSuffix, ""),
	)

	// Попытки складываются в канал, а не в срез: обработчик работает в
	// горутине подписки, и общий срез был бы гонкой.
	attempts := make(chan int, 4)
	done := make(chan broker.Message, 1)
	sub, err := b.Subscribe(context.Background(), topic, group, func(_ context.Context, m broker.Message) error {
		attempts <- m.Attempt
		if m.Attempt == 0 {
			return errors.New("transient")
		}
		done <- m
		return nil
	}, broker.MaxRetries(3), broker.RetryDelay(100*time.Millisecond))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.Publish(ctx, broker.Message{Topic: topic, Body: []byte("payload")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// Первая попытка падает, повтор приходит с Attempt = 1 и проходит.
	if got := recvAttempt(t, attempts); got != 0 {
		t.Fatalf("first attempt = %d, want 0", got)
	}
	m := recv(t, done)
	if m.Attempt != 1 {
		t.Fatalf("Attempt = %d, want 1", m.Attempt)
	}
	if string(m.Body) != "payload" {
		t.Errorf("Body = %q, want payload", m.Body)
	}
	if got := recvAttempt(t, attempts); got != 1 {
		t.Fatalf("second attempt = %d, want 1", got)
	}
}

func TestIntegrationDLQ(t *testing.T) {
	b, cfg := integrationBroker(t)
	const topic, group = "dlq.topic", "worker"
	dlq := dlqTopic(topic, cfg.DLQSuffix, "")
	cleanup(t, b, cfg,
		queueName(cfg.QueuePrefix, topic, group),
		queueName(cfg.QueuePrefix, dlq, "inspector"),
		dlqQueueName(cfg.QueuePrefix, topic, cfg.DLQSuffix, ""),
		dlqQueueName(cfg.QueuePrefix, dlq, cfg.DLQSuffix, ""),
	)

	// Слушатель DLQ-топика подписывается обычным способом: DLQ — такая же
	// тема, поэтому проваленные сообщения можно разбирать тем же API.
	dead := make(chan broker.Message, 1)
	dlqSub, err := b.Subscribe(context.Background(), dlq, "inspector", func(_ context.Context, m broker.Message) error {
		dead <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	defer func() { _ = dlqSub.Close() }()

	sub, err := b.Subscribe(context.Background(), topic, group, func(_ context.Context, _ broker.Message) error {
		return errors.New("bad payload")
	}, broker.MaxRetries(0))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.Publish(ctx, broker.Message{Topic: topic, Body: []byte("broken")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := recv(t, dead)
	if m.Topic != dlq {
		t.Errorf("Topic = %q, want %q", m.Topic, dlq)
	}
	if m.Headers[broker.HeaderTopic] != topic {
		t.Errorf("%s = %q, want %q", broker.HeaderTopic, m.Headers[broker.HeaderTopic], topic)
	}
	if m.Headers[broker.HeaderErrorCode] != "error" {
		t.Errorf("%s = %q, want error", broker.HeaderErrorCode, m.Headers[broker.HeaderErrorCode])
	}
	if got := m.Headers[broker.HeaderError]; got == "" || strings.Contains(got, "bad payload") {
		t.Errorf("%s = %q, want тип ошибки без текста", broker.HeaderError, got)
	}
	if string(m.Body) != "broken" {
		t.Errorf("Body = %q, want broken", m.Body)
	}

	// Копия оседает и в DLQ-очереди <prefix><topic><dlqsuffix> — её читают
	// разбором вручную, без подписки.
	parked := getOne(t, cfg.URL.Reveal(), dlqQueueName(cfg.QueuePrefix, topic, cfg.DLQSuffix, ""))
	if parked.Headers[broker.HeaderTopic] != topic {
		t.Errorf("parked %s = %v", broker.HeaderTopic, parked.Headers[broker.HeaderTopic])
	}
	if string(parked.Body) != "broken" {
		t.Errorf("parked body = %q", parked.Body)
	}
}

func TestIntegrationCustomDLQTopic(t *testing.T) {
	b, cfg := integrationBroker(t)
	const topic, group, custom = "custom.topic", "worker", "dead.custom"
	cleanup(t, b, cfg,
		queueName(cfg.QueuePrefix, topic, group),
		queueName(cfg.QueuePrefix, custom, "inspector"),
		dlqQueueName(cfg.QueuePrefix, custom, cfg.DLQSuffix, ""),
	)

	dead := make(chan broker.Message, 1)
	dlqSub, err := b.Subscribe(context.Background(), custom, "inspector", func(_ context.Context, m broker.Message) error {
		dead <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	defer func() { _ = dlqSub.Close() }()

	sub, err := b.Subscribe(context.Background(), topic, group, func(_ context.Context, _ broker.Message) error {
		return errors.New("boom")
	}, broker.MaxRetries(0), broker.WithDLQ(custom))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.Publish(ctx, broker.Message{Topic: topic, Body: []byte("x")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := recv(t, dead)
	if m.Topic != custom {
		t.Fatalf("Topic = %q, want %q", m.Topic, custom)
	}
	if m.Headers[broker.HeaderTopic] != topic {
		t.Errorf("%s = %q, want %q", broker.HeaderTopic, m.Headers[broker.HeaderTopic], topic)
	}
}

func TestIntegrationCloseIdempotent(t *testing.T) {
	b, cfg := integrationBroker(t)
	const topic, group = "close.topic", "worker"
	cleanup(t, b, cfg,
		queueName(cfg.QueuePrefix, topic, group),
		dlqQueueName(cfg.QueuePrefix, topic, cfg.DLQSuffix, ""),
	)

	sub, err := b.Subscribe(context.Background(), topic, group, func(context.Context, broker.Message) error {
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("subscription close: %v", err)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("second subscription close: %v", err)
	}

	ctx := context.Background()
	if err := b.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: topic}); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("publish after close: want broker.ErrClosed, got %v", err)
	}
	if _, err := b.Subscribe(ctx, topic, group, func(context.Context, broker.Message) error {
		return nil
	}); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("subscribe after close: want broker.ErrClosed, got %v", err)
	}
}

// getOne вычитывает одно сообщение из очереди без потребителя: так
// проверяется, что сообщение действительно осело в DLQ-очереди.
func getOne(t *testing.T, url, queue string) amqp.Delivery {
	t.Helper()
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("channel: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })

	deadline := time.Now().Add(15 * time.Second)
	for {
		d, ok, err := ch.Get(queue, true)
		if err != nil {
			t.Fatalf("get %q: %v", queue, err)
		}
		if ok {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue %q is empty", queue)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
