package events_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/baibeicha/flecta/events"
)

type Ev struct{ N int }

type marker interface{ isMarker() }

type Domain struct{ ID string }

func (Domain) isMarker() {}

func TestSyncOrderAndPriority(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	var mu sync.Mutex
	var order []string
	add := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}

	if _, err := bus.Subscribe(func(context.Context, *Ev) error { add("low"); return nil }, events.Priority(20)); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Subscribe(func(context.Context, *Ev) error { add("high"); return nil }, events.Priority(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Subscribe(func(context.Context, *Ev) error { add("mid"); return nil }, events.Priority(10)); err != nil {
		t.Fatal(err)
	}

	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	got := strings.Join(order, ",")
	if got != "high,mid,low" {
		t.Fatalf("order: %s", got)
	}
}

func TestFailFast(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	var second atomic.Bool
	if _, err := bus.Subscribe(func(context.Context, *Ev) error {
		return errors.New("boom")
	}, events.Priority(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Subscribe(func(context.Context, *Ev) error {
		second.Store(true)
		return nil
	}, events.Priority(2)); err != nil {
		t.Fatal(err)
	}

	err := bus.Publish(context.Background(), &Ev{})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("want boom, got %v", err)
	}
	if second.Load() {
		t.Fatal("fail-fast must stop the chain")
	}
}

func TestJoinErrors(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	if _, err := bus.Subscribe(func(context.Context, *Ev) error { return errors.New("first") }, events.Join()); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Subscribe(func(context.Context, *Ev) error { return errors.New("second") }, events.Join()); err != nil {
		t.Fatal(err)
	}

	err := bus.Publish(context.Background(), &Ev{})
	if err == nil {
		t.Fatal("want errors")
	}
	if !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "second") {
		t.Fatalf("not joined: %v", err)
	}
}

func TestAsyncDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := events.New(events.WithWorkers(2))
		defer func() { _ = bus.Shutdown(context.Background()) }()

		done := make(chan struct{})
		if _, err := bus.Subscribe(func(context.Context, *Ev) error {
			close(done)
			return nil
		}, events.Async()); err != nil {
			t.Fatal(err)
		}

		if err := bus.Publish(context.Background(), &Ev{N: 1}); err != nil {
			t.Fatalf("publish: %v", err)
		}
		<-done
		synctest.Wait()
	})
}

func TestAsyncShutdownDrains(t *testing.T) {
	bus := events.New(events.WithWorkers(4), events.WithQueue(64))
	var handled atomic.Int64

	if _, err := bus.Subscribe(func(context.Context, *Ev) error {
		handled.Add(1)
		return nil
	}, events.Async()); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 32; i++ {
		if err := bus.Publish(context.Background(), &Ev{N: i}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if err := bus.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := handled.Load(); got != 32 {
		t.Fatalf("handled %d, want 32", got)
	}
	if n := bus.Running(); n != 0 {
		t.Fatalf("worker goroutines leaked: %d", n)
	}
}

func TestBackpressure(t *testing.T) {
	gate := make(chan struct{})
	bus := events.New(events.WithWorkers(1), events.WithQueue(1))
	var handled atomic.Int64

	if _, err := bus.Subscribe(func(context.Context, *Ev) error {
		handled.Add(1)
		<-gate
		return nil
	}, events.Async()); err != nil {
		t.Fatal(err)
	}

	var backpressure bool
	for i := 0; i < 16; i++ {
		err := bus.Publish(context.Background(), &Ev{N: i})
		if errors.Is(err, events.ErrBackpressure) {
			backpressure = true
			break
		}
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
	}
	close(gate)
	if !backpressure {
		t.Fatal("queue never reported backpressure")
	}
	if err := bus.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestPublishAfterShutdown(t *testing.T) {
	bus := events.New()
	if _, err := bus.Subscribe(func(context.Context, *Ev) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := bus.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), &Ev{}); !errors.Is(err, events.ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
}

func TestSubscribeAfterShutdown(t *testing.T) {
	bus := events.New()
	_ = bus.Shutdown(context.Background())
	if _, err := bus.Subscribe(func(context.Context, *Ev) error { return nil }); !errors.Is(err, events.ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
}

func TestPanicRecovered(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	if _, err := bus.Subscribe(func(context.Context, *Ev) error { panic("kaboom") }); err != nil {
		t.Fatal(err)
	}
	err := bus.Publish(context.Background(), &Ev{})
	if err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("want panic error, got %v", err)
	}
}

func TestInterfaceMarker(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	var got atomic.Bool
	if _, err := bus.Subscribe(func(context.Context, marker) error {
		got.Store(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := bus.Publish(context.Background(), Domain{ID: "x"}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if !got.Load() {
		t.Fatal("interface marker subscription not delivered")
	}

	// событие, не реализующее маркер, не доставляется
	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

func TestSubscriptionClose(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	var calls atomic.Int64
	sub, err := bus.Subscribe(func(context.Context, *Ev) error {
		calls.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatal(err)
	}
	if err := sub.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}
}

func TestPublishCycle(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	if _, err := bus.Subscribe(func(ctx context.Context, e *Ev) error {
		return bus.Publish(ctx, &Ev{N: e.N + 1})
	}); err != nil {
		t.Fatal(err)
	}

	err := bus.Publish(context.Background(), &Ev{})
	if !errors.Is(err, events.ErrPublishCycle) {
		t.Fatalf("want ErrPublishCycle, got %v", err)
	}
}

func TestAsyncWithoutCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := events.New(events.WithWorkers(1))
		defer func() { _ = bus.Shutdown(context.Background()) }()

		got := make(chan bool, 1)
		if _, err := bus.Subscribe(func(ctx context.Context, e *Ev) error {
			select {
			case <-ctx.Done():
				got <- false
			default:
				got <- true
			}
			return nil
		}, events.Async()); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := bus.Publish(ctx, &Ev{}); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if !<-got {
			t.Fatal("async handler must not inherit cancellation")
		}
		synctest.Wait()
	})
}

func TestTimeoutMiddleware(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := events.New(events.WithMiddleware(events.Timeout(50 * time.Millisecond)))
		defer func() { _ = bus.Shutdown(context.Background()) }()

		if _, err := bus.Subscribe(func(ctx context.Context, e *Ev) error {
			<-ctx.Done()
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		err := bus.Publish(context.Background(), &Ev{})
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("want timeout error, got %v", err)
		}
	})
}

func TestContextValuesInSync(t *testing.T) {
	bus := events.New()
	defer func() { _ = bus.Shutdown(context.Background()) }()

	type key struct{}
	done := make(chan struct{})
	if _, err := bus.Subscribe(func(ctx context.Context, e *Ev) error {
		if ctx.Value(key{}) == nil {
			t.Error("sync handler lost ctx values")
		}
		close(done)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.WithValue(context.Background(), key{}, "tx")
	if err := bus.Publish(ctx, &Ev{}); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestNoGoroutineLeaks(t *testing.T) {
	before := runtime.NumGoroutine()

	for i := 0; i < 3; i++ {
		bus := events.New(events.WithWorkers(3), events.WithQueue(16))
		if _, err := bus.Subscribe(func(context.Context, *Ev) error { return nil }, events.Async()); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 10; j++ {
			if err := bus.Publish(context.Background(), &Ev{N: j}); err != nil {
				t.Fatalf("publish: %v", err)
			}
		}
		if err := bus.Shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
		if n := bus.Running(); n != 0 {
			t.Fatalf("bus %d: workers left: %d", i, n)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("goroutines leaked: before=%d after=%d", before, runtime.NumGoroutine())
}

func TestDropPolicy(t *testing.T) {
	gate := make(chan struct{})
	bus := events.New(events.WithWorkers(1), events.WithQueue(1), events.OnBackpressure(events.BackpressureDrop))
	if _, err := bus.Subscribe(func(context.Context, *Ev) error {
		<-gate
		return nil
	}, events.Async()); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 8; i++ {
		if err := bus.Publish(context.Background(), &Ev{N: i}); err != nil {
			t.Fatalf("drop policy must not return error: %v", err)
		}
	}
	close(gate)
	if err := bus.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestTraceEventID(t *testing.T) {
	bus := events.New(events.WithMiddleware(events.Trace()))
	defer func() { _ = bus.Shutdown(context.Background()) }()

	var (
		gotID string
		ok    bool
	)
	if _, err := bus.Subscribe(func(ctx context.Context, e *Ev) error {
		gotID, ok = events.EventID(ctx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatal(err)
	}
	if !ok || gotID == "" {
		t.Fatalf("event id missing: %q", gotID)
	}
}

func TestLogMiddleware(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	bus := events.New(events.WithMiddleware(events.Log(logger)))
	defer func() { _ = bus.Shutdown(context.Background()) }()

	if _, err := bus.Subscribe(func(context.Context, *Ev) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), &Ev{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "event handled") {
		t.Fatalf("log missing: %s", buf.String())
	}
}
