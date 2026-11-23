package discovery

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeClock — управляемые часы для проверки TTL без реальных задержек.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Unix(1_700_000_000, 0)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeResolver — настраиваемый Resolver для тестов Manager.
type fakeResolver struct {
	mu        sync.Mutex
	calls     int
	instances []Instance
	err       error
	resolve   func(ctx context.Context, service string) ([]Instance, error)
}

func (f *fakeResolver) Resolve(ctx context.Context, service string) ([]Instance, error) {
	f.mu.Lock()
	f.calls++
	fn := f.resolve
	instances := cloneInstances(f.instances)
	err := f.err
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, service)
	}
	return instances, err
}

func (f *fakeResolver) Watch(context.Context, string, func([]Instance)) error {
	return ErrWatchUnsupported
}

func (f *fakeResolver) set(instances []Instance, err error) {
	f.mu.Lock()
	f.instances = cloneInstances(instances)
	f.err = err
	f.mu.Unlock()
}

func (f *fakeResolver) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
