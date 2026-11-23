package broker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryPubSub(t *testing.T) {
	ctx := context.Background()
	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	got := make(chan Message, 4)
	sub, err := b.Subscribe(ctx, "topic", "g", func(_ context.Context, m Message) error {
		got <- m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	if err := b.Publish(ctx, Message{Topic: "topic", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if string(m.Body) != "x" {
			t.Fatalf("body: %s", m.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("message not delivered")
	}
}

func TestMemoryFanoutAndCompetingConsumers(t *testing.T) {
	ctx := context.Background()
	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	var group1, group2 atomic.Int32
	mk := func(c *atomic.Int32) Handler {
		return func(context.Context, Message) error { c.Add(1); return nil }
	}
	if _, err := b.Subscribe(ctx, "t", "g1", mk(&group1)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(ctx, "t", "g2", mk(&group2)); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(ctx, Message{Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && (group1.Load() != 1 || group2.Load() != 1) {
		time.Sleep(time.Millisecond)
	}
	if group1.Load() != 1 || group2.Load() != 1 {
		t.Fatalf("fanout: g1=%d g2=%d", group1.Load(), group2.Load())
	}

	// competing consumers: два подписчика одной группы делят 10 сообщений
	var a, c2 atomic.Int32
	h := func(c *atomic.Int32) Handler {
		return func(context.Context, Message) error { c.Add(1); return nil }
	}
	if _, err := b.Subscribe(ctx, "t2", "workers", h(&a)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(ctx, "t2", "workers", h(&c2)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := b.Publish(ctx, Message{Topic: "t2"}); err != nil {
			t.Fatal(err)
		}
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && a.Load()+c2.Load() != 10 {
		time.Sleep(time.Millisecond)
	}
	if a.Load()+c2.Load() != 10 || a.Load() == 0 || c2.Load() == 0 {
		t.Fatalf("competing: a=%d b=%d", a.Load(), c2.Load())
	}
}

func TestMemoryRetry(t *testing.T) {
	ctx := context.Background()
	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	var calls atomic.Int32
	done := make(chan struct{})
	if _, err := b.Subscribe(ctx, "retry", "g", func(context.Context, Message) error {
		if calls.Add(1) < 3 {
			return errors.New("transient")
		}
		close(done)
		return nil
	}, MaxRetries(5), RetryDelay(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(ctx, Message{Topic: "retry"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("retry did not succeed, calls=%d", calls.Load())
	}
	if calls.Load() < 3 {
		t.Fatalf("calls: %d", calls.Load())
	}
}

func TestMemoryDLQ(t *testing.T) {
	ctx := context.Background()
	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	dlq := make(chan Message, 1)
	if _, err := b.Subscribe(ctx, "dlq", "g", func(_ context.Context, m Message) error {
		dlq <- m
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := b.Subscribe(ctx, "main", "g", func(context.Context, Message) error {
		return errors.New("always fails")
	}, MaxRetries(1), RetryDelay(time.Millisecond), WithDLQ("dlq")); err != nil {
		t.Fatal(err)
	}

	if err := b.Publish(ctx, Message{Topic: "main", Body: []byte("bad")}); err != nil {
		t.Fatal(err)
	}

	select {
	case m := <-dlq:
		if string(m.Body) != "bad" {
			t.Fatalf("body: %s", m.Body)
		}
		if m.Headers[HeaderError] == "" || m.Headers[HeaderTopic] != "main" {
			t.Fatalf("headers: %v", m.Headers)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dlq message not delivered")
	}
}

func TestMemoryClosed(t *testing.T) {
	ctx := context.Background()
	b := NewMemory()
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(ctx, Message{Topic: "x"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("err: %v", err)
	}
	if _, err := b.Subscribe(ctx, "x", "g", func(context.Context, Message) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("subscribe err: %v", err)
	}
}

// eventRecorder — наблюдатель, собирающий события брокера под мьютексом:
// события приходят из горутин подписок, а тест читает их параллельно.
type eventRecorder struct {
	mu     sync.Mutex
	events []Event
}

// Observe реализует Observer.
func (r *eventRecorder) Observe(_ context.Context, ev Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

// matching возвращает копию событий, удовлетворяющих предикату.
func (r *eventRecorder) matching(pred func(Event) bool) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	for _, ev := range r.events {
		if pred(ev) {
			out = append(out, ev)
		}
	}
	return out
}

// waitEvents ждёт, пока наберётся n подходящих событий, и возвращает их.
func (r *eventRecorder) waitEvents(t *testing.T, what string, n int, pred func(Event) bool) []Event {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := r.matching(pred)
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: событий %d, want %d; все события: %+v", what, len(got), n, r.matching(func(Event) bool { return true }))
		}
		time.Sleep(time.Millisecond)
	}
}

// TestMemoryObserverPublishAndHandle проверяет события publish и handle.
func TestMemoryObserverPublishAndHandle(t *testing.T) {
	ctx := context.Background()
	rec := &eventRecorder{}
	RegisterObserver(rec)

	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	const topic = "observer-pub"
	done := make(chan struct{})
	if _, err := b.Subscribe(ctx, topic, "group-1", func(context.Context, Message) error {
		close(done)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := b.Publish(ctx, Message{Topic: topic, Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("message not delivered")
	}

	pubs := rec.waitEvents(t, "publish", 1, func(ev Event) bool {
		return ev.Topic == topic && ev.Op == OpPublish
	})
	if ev := pubs[0]; ev.Broker != brokerName || ev.Group != "" || ev.Attempt != 0 || ev.Err != nil {
		t.Fatalf("publish event = %+v", ev)
	}

	handles := rec.waitEvents(t, "handle", 1, func(ev Event) bool {
		return ev.Topic == topic && ev.Op == OpHandle
	})
	if ev := handles[0]; ev.Broker != brokerName || ev.Group != "group-1" || ev.Attempt != 0 || ev.Err != nil {
		t.Fatalf("handle event = %+v", ev)
	}
}

// TestMemoryObserverRetryAndDLQ проверяет события retry, handle с ошибкой и
// dlq.
func TestMemoryObserverRetryAndDLQ(t *testing.T) {
	ctx := context.Background()
	rec := &eventRecorder{}
	RegisterObserver(rec)

	b := NewMemory()
	t.Cleanup(func() { _ = b.Close(ctx) })

	const (
		topic    = "observer-fail"
		dlqTopic = "observer-fail-dlq"
	)
	dead := make(chan Message, 1)
	if _, err := b.Subscribe(ctx, dlqTopic, "dlq-group", func(_ context.Context, m Message) error {
		dead <- m
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("boom")
	if _, err := b.Subscribe(ctx, topic, "work-group", func(context.Context, Message) error {
		return boom
	}, MaxRetries(1), RetryDelay(time.Millisecond), WithDLQ(dlqTopic)); err != nil {
		t.Fatal(err)
	}

	if err := b.Publish(ctx, Message{Topic: topic, Body: []byte("bad")}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-dead:
		if string(m.Body) != "bad" {
			t.Fatalf("dlq body: %s", m.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dlq message not delivered")
	}

	failed := rec.waitEvents(t, "handle с ошибкой", 2, func(ev Event) bool {
		return ev.Topic == topic && ev.Op == OpHandle && ev.Err != nil
	})
	if failed[0].Attempt != 0 || failed[1].Attempt != 1 {
		t.Fatalf("attempts = %d, %d, want 0, 1", failed[0].Attempt, failed[1].Attempt)
	}
	for _, ev := range failed {
		if ev.Group != "work-group" || !errors.Is(ev.Err, boom) {
			t.Fatalf("handle event = %+v", ev)
		}
	}

	retries := rec.waitEvents(t, "retry", 1, func(ev Event) bool {
		return ev.Topic == topic && ev.Op == OpRetry
	})
	if ev := retries[0]; ev.Group != "work-group" || ev.Attempt != 1 || !errors.Is(ev.Err, boom) {
		t.Fatalf("retry event = %+v", ev)
	}

	dlq := rec.waitEvents(t, "dlq", 1, func(ev Event) bool {
		return ev.Topic == dlqTopic && ev.Op == OpDLQ
	})
	// Публикация в DLQ удалась, поэтому Err у события dlq пуст: это ошибка
	// операции, а не причина отказа.
	if ev := dlq[0]; ev.Broker != brokerName || ev.Group != "work-group" || ev.Attempt != 1 || ev.Err != nil {
		t.Fatalf("dlq event = %+v", ev)
	}
}

// TestNotifyObserversNilObserver проверяет, что nil-наблюдатель и пустой
// список не ломают рассылку.
func TestNotifyObserversNilObserver(t *testing.T) {
	RegisterObserver(nil)
	NotifyObservers(context.Background(), Event{Broker: brokerName, Op: OpPublish})
}
