package resilience

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetrySucceedsAfterFailures(t *testing.T) {
	var calls atomic.Int32
	p := New(Retry(3, Constant(time.Millisecond)))
	err := p.Do(context.Background(), func(context.Context) error {
		if calls.Add(1) < 3 {
			return errors.New("transient")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls: %d", calls.Load())
	}
}

func TestRetryExhausted(t *testing.T) {
	var calls atomic.Int32
	boom := errors.New("boom")
	p := New(Retry(2, Constant(time.Millisecond)))
	err := p.Do(context.Background(), func(context.Context) error {
		calls.Add(1)
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls: %d", calls.Load())
	}
}

func TestPermanentStopsRetries(t *testing.T) {
	var calls atomic.Int32
	p := New(Retry(5, Constant(time.Millisecond)))
	err := p.Do(context.Background(), func(context.Context) error {
		calls.Add(1)
		return Permanent(errors.New("bad request"))
	})
	if !IsPermanent(err) || calls.Load() != 1 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}

func TestTimeout(t *testing.T) {
	p := New(Timeout(20 * time.Millisecond))
	start := time.Now()
	err := p.Do(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("timeout too slow")
	}
}

func TestBreakerOpensAndRecovers(t *testing.T) {
	b := NewBreaker(2, time.Minute)
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	if !b.Allow() || !b.Allow() {
		t.Fatal("closed breaker must allow")
	}
	b.Failure()
	b.Failure()
	if b.Allow() {
		t.Fatal("breaker must be open")
	}

	now = now.Add(2 * time.Minute)
	if !b.Allow() {
		t.Fatal("half-open must allow one probe")
	}
	if b.Allow() {
		t.Fatal("half-open must allow only one probe")
	}
	b.Success()
	if b.State() != "closed" || !b.Allow() {
		t.Fatal("success must close breaker")
	}
}

func TestBreakerResetAndCancelProbe(t *testing.T) {
	b := NewBreaker(2, time.Minute)
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	// Open the breaker.
	b.Failure()
	b.Failure()
	if b.State() != "open" || b.Allow() {
		t.Fatalf("expected open breaker, state=%s", b.State())
	}

	// Move to half-open and start a probe.
	now = now.Add(2 * time.Minute)
	if !b.Allow() {
		t.Fatal("half-open must allow first probe")
	}
	if b.State() != "half-open" {
		t.Fatalf("expected half-open, got %s", b.State())
	}
	if b.Allow() {
		t.Fatal("second concurrent probe must be blocked while probing")
	}

	// CancelProbe frees the probing slot so the next caller can probe.
	b.CancelProbe()
	if !b.Allow() {
		t.Fatal("after CancelProbe, half-open must allow a new probe")
	}
	if b.Allow() {
		t.Fatal("while new probe is active, concurrent probe must be blocked")
	}

	// Reset from half-open (or open) returns breaker to closed with zero failures.
	b.Reset()
	if b.State() != "closed" {
		t.Fatalf("after Reset expected closed, got %s", b.State())
	}
	if !b.Allow() || !b.Allow() {
		t.Fatal("closed breaker after Reset must allow calls")
	}
	// Verify failures counter was reset (1 failure must not open maxFailures=2 breaker).
	b.Failure()
	if b.State() != "closed" {
		t.Fatalf("1 failure after Reset should stay closed, got %s", b.State())
	}
}

func TestBreakerPolicyReturnsErrOpen(t *testing.T) {
	p := New(CircuitBreaker(2, time.Minute))
	boom := errors.New("boom")
	for i := 0; i < 2; i++ {
		if err := p.Do(context.Background(), func(context.Context) error { return boom }); !errors.Is(err, boom) {
			t.Fatalf("err: %v", err)
		}
	}
	if err := p.Do(context.Background(), func(context.Context) error { return nil }); !errors.Is(err, ErrOpen) {
		t.Fatalf("want ErrOpen, got %v", err)
	}
}

func TestBulkhead(t *testing.T) {
	p := New(Bulkhead(1))

	firstStarted := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = p.Do(context.Background(), func(context.Context) error {
			close(firstStarted)
			<-release
			return nil
		})
	}()
	<-firstStarted

	var secondRan atomic.Bool
	secondDone := make(chan struct{})
	go func() {
		_ = p.Do(context.Background(), func(context.Context) error {
			secondRan.Store(true)
			return nil
		})
		close(secondDone)
	}()

	time.Sleep(20 * time.Millisecond)
	if secondRan.Load() {
		t.Fatal("second call must wait for the bulkhead slot")
	}

	close(release)
	wg.Wait()
	<-secondDone
	if !secondRan.Load() {
		t.Fatal("second call must run after release")
	}
}

func TestContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := New(Retry(3, Constant(time.Millisecond))).Do(ctx, func(context.Context) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err: %v", err)
	}
}

func TestBackoff(t *testing.T) {
	exp := Exponential(100*time.Millisecond, 300*time.Millisecond)
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 100 * time.Millisecond},
		{2, 200 * time.Millisecond},
		{3, 300 * time.Millisecond},
		{10, 300 * time.Millisecond},
	}
	for _, c := range cases {
		if got := exp(c.attempt); got != c.want {
			t.Fatalf("attempt %d: %s != %s", c.attempt, got, c.want)
		}
	}
	if got := Constant(time.Second)(5); got != time.Second {
		t.Fatalf("constant: %s", got)
	}
}

func TestBreakerPolicyPanicInHalfOpenDoesNotWedge(t *testing.T) {
	p := New(CircuitBreaker(1, time.Minute))
	now := time.Unix(1000, 0)
	p.breaker.now = func() time.Time { return now }

	// Trip the breaker to open.
	boom := errors.New("boom")
	if err := p.Do(context.Background(), func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err: %v", err)
	}
	if p.breaker.State() != "open" {
		t.Fatalf("expected open, got %s", p.breaker.State())
	}

	// Advance past cooldown so the next call enters half-open (probing = true) and panics.
	now = now.Add(2 * time.Minute)
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_ = p.Do(context.Background(), func(context.Context) error {
			panic("probe panic")
		})
	}()
	if panicked != "probe panic" {
		t.Fatalf("expected re-panicked value %q, got %v", "probe panic", panicked)
	}
	if p.breaker.State() != "open" {
		t.Fatalf("expected open after half-open panic, got %s", p.breaker.State())
	}

	// Advance past cooldown again; breaker must not be wedged and must allow a new probe.
	now = now.Add(2 * time.Minute)
	if err := p.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("subsequent probe after cooldown failed: %v", err)
	}
	if p.breaker.State() != "closed" {
		t.Fatalf("expected closed after successful probe, got %s", p.breaker.State())
	}
}
