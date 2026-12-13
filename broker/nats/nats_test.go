package nats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
	"github.com/nats-io/nats-server/v2/server"
	natsc "github.com/nats-io/nats.go"
)

// Тесты поднимают встроенный NATS-сервер с JetStream. Если это невозможно
// (сборка без nats-server, запрет на локальные порты), используется адрес из
// FLECTA_TEST_NATS_URL; без него тесты пропускаются.

var streamSeq atomic.Uint64

const testTimeout = 15 * time.Second

// embeddedURL запускает NATS с JetStream на свободном порту.
func embeddedURL(t *testing.T) (string, error) {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		Port:      -1,
		JetStream: true,
		StoreDir:  t.TempDir(),
		NoLog:     true,
		NoSigs:    true,
	})
	if err != nil {
		return "", err
	}
	go srv.Start()
	if !srv.ReadyForConnections(testTimeout) {
		srv.Shutdown()
		return "", errors.New("server did not become ready")
	}
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL(), nil
}

// testURL отдаёт адрес NATS для теста.
func testURL(t *testing.T) string {
	t.Helper()
	if url, err := embeddedURL(t); err == nil {
		return url
	} else if env := os.Getenv("FLECTA_TEST_NATS_URL"); env != "" {
		t.Logf("embedded NATS unavailable (%v), using FLECTA_TEST_NATS_URL", err)
		return env
	} else {
		t.Skipf("embedded NATS unavailable: %v", err)
	}
	return ""
}

// uniqueStream возвращает уникальное имя stream, чтобы тесты не пересекались
// на общем внешнем NATS.
func uniqueStream(t *testing.T, prefix string) string {
	t.Helper()
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixNano(), streamSeq.Add(1))
}

// testBroker создаёт брокер и закрывает его после теста.
func testBroker(t *testing.T, cfg *Section) *Broker {
	t.Helper()
	cfg.URL = testURL(t)
	if cfg.Stream == "" {
		cfg.Stream = uniqueStream(t, "FLECTA_TEST")
	}
	b, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		if err := b.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return b
}

func waitMessage(t *testing.T, ch <-chan broker.Message) broker.Message {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(testTimeout):
		t.Fatal("message not delivered")
		return broker.Message{}
	}
}

func TestPublishSubscribe(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.>"}})

	got := make(chan broker.Message, 4)
	sub, err := b.Subscribe(ctx, "it.orders", "it-orders", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	err = b.Publish(ctx,
		broker.Message{
			Topic:   "it.orders",
			Key:     "k1",
			Body:    []byte("one"),
			Headers: map[string]string{"x-tag": "first"},
		},
		broker.Message{Topic: "it.orders", Body: []byte("two")},
	)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	first := waitMessage(t, got)
	if string(first.Body) != "one" {
		t.Fatalf("body: %q", first.Body)
	}
	if first.Topic != "it.orders" {
		t.Fatalf("topic: %q", first.Topic)
	}
	if first.Key != "k1" {
		t.Fatalf("key: %q", first.Key)
	}
	if first.Headers[broker.HeaderKey] != "k1" {
		t.Fatalf("key header: %v", first.Headers)
	}
	if first.Headers["x-tag"] != "first" {
		t.Fatalf("custom header: %v", first.Headers)
	}
	if first.Attempt != 0 {
		t.Fatalf("attempt: %d", first.Attempt)
	}
	if first.Timestamp.IsZero() {
		t.Fatal("timestamp is zero")
	}

	second := waitMessage(t, got)
	if string(second.Body) != "two" {
		t.Fatalf("body: %q", second.Body)
	}
}

func TestFanoutGroups(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.fanout.>"}})

	var first, second atomic.Int32
	if _, err := b.Subscribe(ctx, "it.fanout.event", "group-a", func(context.Context, broker.Message) error {
		first.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("Subscribe a: %v", err)
	}
	if _, err := b.Subscribe(ctx, "it.fanout.event", "group-b", func(context.Context, broker.Message) error {
		second.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("Subscribe b: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.fanout.event", Body: []byte("x")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) && (first.Load() != 1 || second.Load() != 1) {
		time.Sleep(5 * time.Millisecond)
	}
	if first.Load() != 1 || second.Load() != 1 {
		t.Fatalf("fanout: a=%d b=%d", first.Load(), second.Load())
	}
}

func TestRetryUntilSuccess(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.retry.>"}})

	var (
		mu       sync.Mutex
		attempts []int
	)
	succeeded := make(chan struct{})
	sub, err := b.Subscribe(ctx, "it.retry.orders", "retry", func(_ context.Context, m broker.Message) error {
		mu.Lock()
		attempts = append(attempts, m.Attempt)
		mu.Unlock()
		if m.Attempt < 2 {
			return errors.New("transient")
		}
		close(succeeded)
		return nil
	}, broker.MaxRetries(5), broker.RetryDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	if err := b.Publish(ctx, broker.Message{Topic: "it.retry.orders", Body: []byte("x")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case <-succeeded:
	case <-time.After(testTimeout):
		t.Fatal("retry did not succeed")
	}

	mu.Lock()
	got := append([]int(nil), attempts...)
	mu.Unlock()
	if len(got) < 3 {
		t.Fatalf("attempts: %v", got)
	}
	for i, attempt := range got[:3] {
		if attempt != i {
			t.Fatalf("attempt numbers: %v", got)
		}
	}
}

func TestDLQDefaultSuffix(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.dlq.>"}})

	dlqCh := make(chan broker.Message, 1)
	dlqSub, err := b.Subscribe(ctx, "it.dlq.orders"+DefaultDLQSuffix, "dlq-reader", func(_ context.Context, m broker.Message) error {
		dlqCh <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	t.Cleanup(func() { _ = dlqSub.Close() })

	var calls atomic.Int32
	mainSub, err := b.Subscribe(ctx, "it.dlq.orders", "main", func(context.Context, broker.Message) error {
		calls.Add(1)
		return errors.New("boom")
	}, broker.MaxRetries(2), broker.RetryDelay(5*time.Millisecond))
	if err != nil {
		t.Fatalf("Subscribe main: %v", err)
	}
	t.Cleanup(func() { _ = mainSub.Close() })

	if err := b.Publish(ctx, broker.Message{
		Topic: "it.dlq.orders",
		Key:   "dlq-key",
		Body:  []byte("bad"),
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := waitMessage(t, dlqCh)
	if string(m.Body) != "bad" {
		t.Fatalf("body: %q", m.Body)
	}
	if m.Topic != "it.dlq.orders"+DefaultDLQSuffix {
		t.Fatalf("dlq topic: %q", m.Topic)
	}
	if got := m.Headers[broker.HeaderTopic]; got != "it.dlq.orders" {
		t.Fatalf("original topic header: %q", got)
	}
	if got := m.Headers[broker.HeaderError]; got == "" {
		t.Fatalf("error header is empty: %v", m.Headers)
	}
	if m.Attempt != 2 {
		t.Fatalf("dlq attempt: %d", m.Attempt)
	}
	if m.Key != "dlq-key" {
		t.Fatalf("dlq key: %q", m.Key)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("handler calls: %d", got)
	}
}

func TestDLQCustomTopic(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.custom.>"}})

	dlqCh := make(chan broker.Message, 1)
	if _, err := b.Subscribe(ctx, "it.custom.dead", "dead-reader", func(_ context.Context, m broker.Message) error {
		dlqCh <- m
		return nil
	}); err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	if _, err := b.Subscribe(ctx, "it.custom.main", "main", func(context.Context, broker.Message) error {
		return errors.New("always")
	}, broker.MaxRetries(0), broker.RetryDelay(5*time.Millisecond), broker.WithDLQ("it.custom.dead")); err != nil {
		t.Fatalf("Subscribe main: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.custom.main", Body: []byte("bad")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := waitMessage(t, dlqCh)
	if m.Topic != "it.custom.dead" {
		t.Fatalf("dlq topic: %q", m.Topic)
	}
	if got := m.Headers[broker.HeaderTopic]; got != "it.custom.main" {
		t.Fatalf("original topic header: %q", got)
	}
}

func TestLazySubjects(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{}) // Subjects пуст: топики появляются из Subscribe/Publish

	// Подписка до публикации тоже должна создать subjects в stream.
	got := make(chan broker.Message, 1)
	sub, err := b.Subscribe(ctx, "lazy.alpha", "lazy", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	if err := b.Publish(ctx, broker.Message{Topic: "lazy.alpha", Body: []byte("a")}); err != nil {
		t.Fatalf("Publish alpha: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "lazy.beta", Body: []byte("b")}); err != nil {
		t.Fatalf("Publish beta: %v", err)
	}

	stream, err := b.js.Stream(ctx, b.streamName)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	want := []string{
		"lazy.alpha",
		"lazy.alpha" + DefaultDLQSuffix,
		"lazy.beta",
		"lazy.beta" + DefaultDLQSuffix,
	}
	for _, subject := range want {
		if !contains(info.Config.Subjects, subject) {
			t.Fatalf("stream subjects %v do not contain %q", info.Config.Subjects, subject)
		}
	}

	m := waitMessage(t, got)
	if string(m.Body) != "a" {
		t.Fatalf("body: %q", m.Body)
	}
}

func TestWildcardSubscription(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.wild.>"}})

	got := make(chan broker.Message, 2)
	sub, err := b.Subscribe(ctx, "it.wild.>", "wild", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	if err := b.Publish(ctx,
		broker.Message{Topic: "it.wild.alpha", Body: []byte("a")},
		broker.Message{Topic: "it.wild.beta", Body: []byte("b")},
	); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	bodies := map[string]bool{}
	for i := 0; i < 2; i++ {
		bodies[string(waitMessage(t, got).Body)] = true
	}
	if !bodies["a"] || !bodies["b"] {
		t.Fatalf("bodies: %v", bodies)
	}
}

func TestPublishIdempotentByKey(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.dedup.>"}})

	if err := b.Publish(ctx, broker.Message{Topic: "it.dedup.orders", Key: "same", Body: []byte("first")}); err != nil {
		t.Fatalf("Publish first: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.dedup.orders", Key: "same", Body: []byte("second")}); err != nil {
		t.Fatalf("Publish second: %v", err)
	}

	got := make(chan broker.Message, 2)
	sub, err := b.Subscribe(ctx, "it.dedup.orders", "dedup", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	first := waitMessage(t, got)
	if string(first.Body) != "first" {
		t.Fatalf("body: %q", first.Body)
	}
	select {
	case extra := <-got:
		t.Fatalf("duplicate message delivered: %q", extra.Body)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestDurableConsumerSurvivesReconnect(t *testing.T) {
	ctx := context.Background()
	url := testURL(t)
	stream := uniqueStream(t, "FLECTA_DURABLE")

	first, err := New(ctx, &Section{URL: url, Stream: stream, Subjects: []string{"dur.>"}})
	if err != nil {
		t.Fatalf("New first: %v", err)
	}
	firstCh := make(chan broker.Message, 1)
	firstSub, err := first.Subscribe(ctx, "dur.event", "dur-group", func(_ context.Context, m broker.Message) error {
		firstCh <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe first: %v", err)
	}
	if err := first.Publish(ctx, broker.Message{Topic: "dur.event", Body: []byte("one")}); err != nil {
		t.Fatalf("Publish first: %v", err)
	}
	if m := waitMessage(t, firstCh); string(m.Body) != "one" {
		t.Fatalf("body: %q", m.Body)
	}
	if err := firstSub.Close(); err != nil {
		t.Fatalf("Close first sub: %v", err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatalf("Close first: %v", err)
	}

	second, err := New(ctx, &Section{URL: url, Stream: stream, Subjects: []string{"dur.>"}})
	if err != nil {
		t.Fatalf("New second: %v", err)
	}
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		if err := second.Close(cctx); err != nil {
			t.Errorf("Close second: %v", err)
		}
	})
	secondCh := make(chan broker.Message, 1)
	secondSub, err := second.Subscribe(ctx, "dur.event", "dur-group", func(_ context.Context, m broker.Message) error {
		secondCh <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe second: %v", err)
	}
	t.Cleanup(func() { _ = secondSub.Close() })

	if err := second.Publish(ctx, broker.Message{Topic: "dur.event", Body: []byte("two")}); err != nil {
		t.Fatalf("Publish second: %v", err)
	}
	m := waitMessage(t, secondCh)
	if string(m.Body) != "two" {
		t.Fatalf("redelivered old message: %q", m.Body)
	}
}

func TestWorkersProcessAllMessages(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.work.>"}})

	const total = 40
	var received atomic.Int32
	done := make(chan struct{})
	sub, err := b.Subscribe(ctx, "it.work.items", "work", func(_ context.Context, m broker.Message) error {
		if received.Add(1) == total {
			close(done)
		}
		return nil
	}, broker.Workers(4))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	for i := 0; i < total; i++ {
		if err := b.Publish(ctx, broker.Message{Topic: "it.work.items", Body: []byte("x")}); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	select {
	case <-done:
	case <-time.After(testTimeout):
		t.Fatalf("processed %d of %d messages", received.Load(), total)
	}
	// Ни одна обработка не должна случиться дважды.
	time.Sleep(100 * time.Millisecond)
	if got := received.Load(); got != total {
		t.Fatalf("received: %d, want %d", got, total)
	}
}

func TestStarSubjectDLQ(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.star.*"}})

	// Для маски "*" DLQ-двойник добавляется как отдельный subject.
	stream, err := b.js.Stream(ctx, b.streamName)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	for _, want := range []string{"it.star.*", "it.star.*" + DefaultDLQSuffix} {
		if !contains(info.Config.Subjects, want) {
			t.Fatalf("stream subjects %v do not contain %q", info.Config.Subjects, want)
		}
	}

	dlqCh := make(chan broker.Message, 1)
	if _, err := b.Subscribe(ctx, "it.star.items"+DefaultDLQSuffix, "star-dlq", func(_ context.Context, m broker.Message) error {
		dlqCh <- m
		return nil
	}); err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	if _, err := b.Subscribe(ctx, "it.star.items", "star-main", func(context.Context, broker.Message) error {
		return errors.New("boom")
	}, broker.MaxRetries(0), broker.RetryDelay(5*time.Millisecond)); err != nil {
		t.Fatalf("Subscribe main: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.star.items", Body: []byte("bad")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := waitMessage(t, dlqCh)
	if m.Topic != "it.star.items"+DefaultDLQSuffix {
		t.Fatalf("dlq topic: %q", m.Topic)
	}
}

func TestNewValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := New(ctx, nil); err == nil {
		t.Fatal("New(nil): want error")
	}
	if _, err := New(ctx, &Section{Stream: "bad.name"}); err == nil {
		t.Fatal("New(bad stream name): want error")
	}
	if _, err := New(ctx, &Section{Subjects: []string{"bad..subject"}}); err == nil {
		t.Fatal("New(bad subject): want error")
	}
}

func TestSubscribeValidation(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.sub.>"}})

	if _, err := b.Subscribe(ctx, "it.sub.orders", "g", nil); err == nil {
		t.Fatal("Subscribe(nil handler): want error")
	}
	if _, err := b.Subscribe(ctx, "it.sub.>.orders", "g", func(context.Context, broker.Message) error { return nil }); err == nil {
		t.Fatal("Subscribe(invalid topic): want error")
	}
	if _, err := b.Subscribe(ctx, "it.sub.orders", "g", func(context.Context, broker.Message) error { return nil }); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
}

func TestSleepContext(t *testing.T) {
	if !sleepContext(context.Background(), time.Millisecond) {
		t.Fatal("sleepContext returned false for a live context")
	}
	if !sleepContext(context.Background(), 0) {
		t.Fatal("sleepContext returned false for zero duration")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepContext(ctx, time.Second) {
		t.Fatal("sleepContext returned true for a canceled context")
	}
}

func TestHealthCheck(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.health.>"}})
	if err := b.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	if err := b.Publish(ctx); err != nil {
		t.Fatalf("Publish without messages: %v", err)
	}
}

func TestSectionDefaults(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{
		Subjects:   []string{"it.def.>"},
		Retries:    1,
		RetryDelay: 5 * time.Millisecond,
	})

	dlqCh := make(chan broker.Message, 1)
	if _, err := b.Subscribe(ctx, "it.def.orders"+DefaultDLQSuffix, "def-dlq", func(_ context.Context, m broker.Message) error {
		dlqCh <- m
		return nil
	}); err != nil {
		t.Fatalf("Subscribe dlq: %v", err)
	}
	var calls atomic.Int32
	if _, err := b.Subscribe(ctx, "it.def.orders", "def-main", func(context.Context, broker.Message) error {
		calls.Add(1)
		return errors.New("nope")
	}); err != nil {
		t.Fatalf("Subscribe main: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.def.orders", Body: []byte("bad")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	m := waitMessage(t, dlqCh)
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler calls: %d, want 2 (initial + 1 retry)", got)
	}
	if m.Attempt != 1 {
		t.Fatalf("dlq attempt: %d", m.Attempt)
	}
}

func TestConcurrentLazySubjects(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{}) // все subjects создаются лениво

	const publishers, perPublisher = 5, 4
	var wg sync.WaitGroup
	errs := make(chan error, publishers*perPublisher)
	for p := 0; p < publishers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perPublisher; i++ {
				topic := fmt.Sprintf("conc.%d.%d", p, i)
				if err := b.Publish(ctx, broker.Message{Topic: topic, Body: []byte("x")}); err != nil {
					errs <- err
				}
			}
		}(p)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Publish: %v", err)
	}

	stream, err := b.js.Stream(ctx, b.streamName)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	for p := 0; p < publishers; p++ {
		for i := 0; i < perPublisher; i++ {
			topic := fmt.Sprintf("conc.%d.%d", p, i)
			for _, want := range []string{topic, topic + DefaultDLQSuffix} {
				if !contains(info.Config.Subjects, want) {
					t.Fatalf("stream subjects %v do not contain %q", info.Config.Subjects, want)
				}
			}
		}
	}
}

func TestCloseIdempotent(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.close.>"}})

	sub, err := b.Subscribe(ctx, "it.close.orders", "close", func(context.Context, broker.Message) error { return nil })
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	if err := b.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.close.orders"}); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("publish after close: %v", err)
	}
	if _, err := b.Subscribe(ctx, "it.close.orders", "g", func(context.Context, broker.Message) error { return nil }); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("subscribe after close: %v", err)
	}
	if err := b.HealthCheck(ctx); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("health after close: %v", err)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("subscription Close: %v", err)
	}
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	b := testBroker(t, &Section{Subjects: []string{"it.valid.>"}})

	cases := []broker.Message{
		{Topic: ""},
		{Topic: "it.bad.*"},
		{Topic: "it.bad.", Body: []byte("x")},
		{Topic: "it.valid.ok", Headers: map[string]string{"bad:name": "v"}},
		{Topic: "it.valid.ok", Headers: map[string]string{"x": "bad\nvalue"}},
	}
	for _, msg := range cases {
		if err := b.Publish(ctx, msg); err == nil {
			t.Fatalf("Publish(%+v): want error", msg)
		}
	}
	if err := b.Publish(ctx, broker.Message{Topic: "it.valid.ok", Body: []byte("ok")}); err != nil {
		t.Fatalf("Publish valid: %v", err)
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "nats://user:password@host:4222", want: "nats://user:***@host:4222"},
		{raw: "nats://user@host:4222", want: "nats://user@host:4222"},
		{raw: "nats://host:4222", want: "nats://host:4222"},
		{raw: "://broken", want: "<invalid url>"},
	}
	for _, tt := range tests {
		if got := redactURL(tt.raw); got != tt.want {
			t.Errorf("redactURL(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

func TestConnectErrorRedactsPassword(t *testing.T) {
	const password = "s3cr3t-pass"
	for _, raw := range []string{
		"nats://user:" + password + "@127.0.0.1:1",        // соединение отклонено
		"nats://user:" + password + "@127.0.0.1:notaport", // невалидный порт
		"nats://user:" + password + "@",                   // нет host
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := New(context.Background(), &Section{
				URL:    raw,
				Stream: uniqueStream(t, "FLECTA_REDACT"),
			})
			if err == nil {
				t.Fatal("want connect error")
			}
			msg := err.Error()
			if strings.Contains(msg, password) {
				t.Fatalf("password leaked into error: %q", msg)
			}
			if strings.Contains(msg, raw) {
				t.Fatalf("raw URL leaked into error: %q", msg)
			}
			if strings.Contains(raw, "@127.0.0.1:1") && !strings.Contains(msg, "nats://user:***@") {
				t.Fatalf("URL is not redacted as expected: %q", msg)
			}
		})
	}
}

func TestEnableIdempotent(t *testing.T) {
	url := testURL(t)
	Enable()
	Enable() // повторный вызов не должен регистрировать компоненты заново

	ctx := context.Background()
	app := flecta.New(
		flecta.Set("flecta.nats.url", url),
		flecta.Set("flecta.nats.stream", uniqueStream(t, "FLECTA_ENABLE")),
		flecta.Set("flecta.nats.subjects", []string{"enable.>"}),
	)
	if err := app.Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		if err := app.Close(cctx); err != nil {
			t.Errorf("app.Close: %v", err)
		}
	})

	b, err := di.Resolve[*Broker](app.Container())
	if err != nil {
		t.Fatalf("resolve *Broker: %v", err)
	}

	got := make(chan broker.Message, 1)
	sub, err := b.Subscribe(ctx, "enable.event", "enable", func(_ context.Context, m broker.Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := b.Publish(ctx, broker.Message{Topic: "enable.event", Body: []byte("hi")}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if m := waitMessage(t, got); string(m.Body) != "hi" {
		t.Fatalf("body: %q", m.Body)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("Close sub: %v", err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestConnectOptionsAuthAndTLS(t *testing.T) {
	sec := &Section{
		URL:      DefaultURL,
		Stream:   DefaultStream,
		TLS:      &TLSSection{Enabled: true, ServerName: "nats.internal", InsecureSkipVerify: true},
		Token:    config.Secret("secret-tok"),
		User:     "alice",
		Password: config.Secret("hunter2"),
	}
	opts, err := connectOptions(sec)
	if err != nil {
		t.Fatalf("connectOptions: %v", err)
	}
	var no natsc.Options
	for _, opt := range opts {
		if err := opt(&no); err != nil {
			t.Fatalf("apply option: %v", err)
		}
	}
	if !no.Secure || no.TLSConfig == nil || no.TLSConfig.ServerName != "nats.internal" || !no.TLSConfig.InsecureSkipVerify {
		t.Fatalf("unexpected TLS options: Secure=%v TLSConfig=%+v", no.Secure, no.TLSConfig)
	}
	if no.Token != "secret-tok" {
		t.Fatalf("Token = %q, want secret-tok", no.Token)
	}
	if no.User != "alice" || no.Password != "hunter2" {
		t.Fatalf("User/Password = %q/%q, want alice/hunter2", no.User, no.Password)
	}
}

func TestConnectOptionsInvalidTLS(t *testing.T) {
	_, err := connectOptions(&Section{
		TLS: &TLSSection{CertFile: "only-cert.pem"},
	})
	if err == nil {
		t.Fatal("expected error when cert_file set without key_file")
	}
}

func TestPublishObserverPerMessageErrorAttribution(t *testing.T) {
	b := testBroker(t, &Section{Subjects: []string{"it.attr.*"}})
	ctx := context.Background()

	var mu sync.Mutex
	events := make([]broker.Event, 0, 2)
	broker.RegisterObserver(broker.ObserverFunc(func(_ context.Context, ev broker.Event) {
		if ev.Broker != brokerName || ev.Op != broker.OpPublish {
			return
		}
		if ev.Topic == "" || ev.Topic == "it.attr.ok" {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
	}))

	err := b.Publish(ctx,
		broker.Message{Topic: "", Body: []byte("bad")},
		broker.Message{Topic: "it.attr.ok", Body: []byte("good")},
	)
	if err == nil {
		t.Fatal("expected error for batch with invalid message")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(events), events)
	}
	var sawBad, sawOK bool
	for _, ev := range events {
		switch ev.Topic {
		case "":
			sawBad = true
			if ev.Err == nil {
				t.Fatal("invalid message event has nil Err")
			}
		case "it.attr.ok":
			sawOK = true
			if ev.Err != nil {
				t.Fatalf("valid message event got Err=%v, want nil", ev.Err)
			}
		}
	}
	if !sawBad || !sawOK {
		t.Fatalf("missing expected events: sawBad=%v sawOK=%v", sawBad, sawOK)
	}
}
