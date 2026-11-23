package discovery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagerDefaults(t *testing.T) {
	m := NewManager(&fakeResolver{})
	t.Cleanup(func() { _ = m.Close() })

	if m.ttl != DefaultTTL {
		t.Fatalf("ttl: %s", m.ttl)
	}
	if m.interval != DefaultTTL/2 {
		t.Fatalf("interval: %s", m.interval)
	}
	if m.timeout != DefaultTimeout {
		t.Fatalf("timeout: %s", m.timeout)
	}
}

func TestManagerCachesUntilTTL(t *testing.T) {
	clock := newFakeClock()
	fr := &fakeResolver{instances: []Instance{{
		Addr:     "a:1",
		Weight:   2,
		Metadata: map[string]string{"zone": "a"},
	}}}
	m := NewManager(fr, WithTTL(time.Minute), WithRefreshInterval(0))
	t.Cleanup(func() { _ = m.Close() })
	m.now = clock.Now

	got, err := m.Get(context.Background(), "users")
	if err != nil {
		t.Fatalf("first get: %v", err)
	}
	if len(got) != 1 || got[0].Addr != "a:1" {
		t.Fatalf("first instances: %+v", got)
	}

	// Полученный срез — копия: мутация не должна портить кеш.
	got[0].Addr = "mutated:1"
	got[0].Metadata["zone"] = "mutated"

	clock.Advance(59 * time.Second)
	got, err = m.Get(context.Background(), "users")
	if err != nil {
		t.Fatalf("cached get: %v", err)
	}
	if got[0].Addr != "a:1" || got[0].Metadata["zone"] != "a" {
		t.Fatalf("cache was mutated: %+v", got[0])
	}
	if calls := fr.callCount(); calls != 1 {
		t.Fatalf("calls within TTL: %d", calls)
	}

	clock.Advance(2 * time.Second)
	if _, err := m.Get(context.Background(), "users"); err != nil {
		t.Fatalf("get after TTL: %v", err)
	}
	if calls := fr.callCount(); calls != 2 {
		t.Fatalf("calls after TTL: %d", calls)
	}
}

func TestManagerRefreshErrorKeepsStale(t *testing.T) {
	clock := newFakeClock()
	boom := errors.New("dns down")
	fr := &fakeResolver{instances: []Instance{{Addr: "a:1"}}}

	var reports atomic.Int32
	m := NewManager(fr,
		WithTTL(time.Minute),
		WithRefreshInterval(0),
		WithErrorHandler(func(service string, err error) {
			if service != "users" || !errors.Is(err, boom) {
				t.Errorf("unexpected report: service=%q err=%v", service, err)
			}
			reports.Add(1)
		}),
	)
	t.Cleanup(func() { _ = m.Close() })
	m.now = clock.Now

	if _, err := m.Get(context.Background(), "users"); err != nil {
		t.Fatalf("first get: %v", err)
	}

	clock.Advance(2 * time.Minute)
	fr.set(nil, boom)

	got, err := m.Get(context.Background(), "users")
	if err != nil {
		t.Fatalf("stale value must be served without error, got %v", err)
	}
	if len(got) != 1 || got[0].Addr != "a:1" {
		t.Fatalf("stale instances: %+v", got)
	}
	if reports.Load() != 1 {
		t.Fatalf("error reports: %d", reports.Load())
	}
	if calls := fr.callCount(); calls != 2 {
		t.Fatalf("calls: %d", calls)
	}
}

func TestManagerFirstError(t *testing.T) {
	boom := errors.New("resolver boom")
	fr := &fakeResolver{}
	fr.set(nil, boom)

	m := NewManager(fr, WithRefreshInterval(0))
	t.Cleanup(func() { _ = m.Close() })

	_, err := m.Get(context.Background(), "users")
	if !errors.Is(err, boom) {
		t.Fatalf("want wrapped %v, got %v", boom, err)
	}
	if !strings.Contains(err.Error(), "users") {
		t.Fatalf("error must name the service: %v", err)
	}
}

func TestManagerDedupConcurrentGet(t *testing.T) {
	fr := &fakeResolver{}
	fr.resolve = func(context.Context, string) ([]Instance, error) {
		time.Sleep(10 * time.Millisecond)
		return []Instance{{Addr: "a:1"}}, nil
	}
	m := NewManager(fr, WithRefreshInterval(0))
	t.Cleanup(func() { _ = m.Close() })

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := m.Get(context.Background(), "users")
			if err == nil && (len(got) != 1 || got[0].Addr != "a:1") {
				err = errors.New("unexpected instances")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("get: %v", err)
		}
	}
	if calls := fr.callCount(); calls != 1 {
		t.Fatalf("concurrent gets must be deduplicated, calls: %d", calls)
	}
}

func TestManagerBackgroundRefresh(t *testing.T) {
	fr := &fakeResolver{instances: []Instance{{Addr: "a:1"}}}
	m := NewManager(fr, WithTTL(10*time.Millisecond), WithRefreshInterval(3*time.Millisecond))
	t.Cleanup(func() { _ = m.Close() })

	if _, err := m.Get(context.Background(), "users"); err != nil {
		t.Fatalf("first get: %v", err)
	}

	waitFor(t, 2*time.Second, "background refresh", func() bool {
		return fr.callCount() >= 2
	})

	fr.set([]Instance{{Addr: "b:2"}}, nil)
	waitFor(t, 2*time.Second, "cache update", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		e := m.entries["users"]
		return e != nil && len(e.instances) == 1 && e.instances[0].Addr == "b:2"
	})

	got, err := m.Get(context.Background(), "users")
	if err != nil {
		t.Fatalf("get after refresh: %v", err)
	}
	if got[0].Addr != "b:2" {
		t.Fatalf("instances: %+v", got)
	}
}

func TestManagerWatchRefreshesService(t *testing.T) {
	fr := &fakeResolver{instances: []Instance{{Addr: "a:1"}}}
	// Большой период: обновление должно произойти по kick от Watch.
	m := NewManager(fr, WithRefreshInterval(time.Hour))
	t.Cleanup(func() { _ = m.Close() })

	m.Watch("users")

	waitFor(t, 2*time.Second, "watched service refresh", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.entries["users"] != nil
	})

	got, err := m.Get(context.Background(), "users")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got[0].Addr != "a:1" {
		t.Fatalf("instances: %+v", got)
	}
	if calls := fr.callCount(); calls != 1 {
		t.Fatalf("watch refresh calls: %d", calls)
	}
}

func TestManagerCloseStopsRefresher(t *testing.T) {
	fr := &fakeResolver{instances: []Instance{{Addr: "a:1"}}}
	m := NewManager(fr, WithTTL(time.Hour), WithRefreshInterval(2*time.Millisecond))
	defer m.Close()

	if _, err := m.Get(context.Background(), "users"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	m.mu.Lock()
	started, done := m.started, m.done
	m.mu.Unlock()
	if !started || done == nil {
		t.Fatal("refresher must have been started")
	}
	select {
	case <-done:
	default:
		t.Fatal("refresher goroutine is still running after Close")
	}

	calls := fr.callCount()
	time.Sleep(10 * time.Millisecond)
	if got := fr.callCount(); got != calls {
		t.Fatalf("refresh continued after Close: %d -> %d", calls, got)
	}

	if _, err := m.Get(context.Background(), "users"); !errors.Is(err, ErrClosed) {
		t.Fatalf("get after Close: want ErrClosed, got %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}

	m.Watch("users") // после Close — no-op, не должен паниковать
}

func TestManagerCloseUnblocksResolve(t *testing.T) {
	var once sync.Once
	entered := make(chan struct{}, 1)

	fr := &fakeResolver{}
	fr.resolve = func(ctx context.Context, _ string) ([]Instance, error) {
		first := false
		once.Do(func() { first = true })
		if first {
			return []Instance{{Addr: "a:1"}}, nil
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}

	m := NewManager(fr,
		WithTTL(5*time.Millisecond),
		WithRefreshInterval(2*time.Millisecond),
		WithTimeout(time.Second),
	)
	if _, err := m.Get(context.Background(), "users"); err != nil {
		t.Fatalf("get: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background refresh did not start")
	}

	closed := make(chan struct{})
	go func() {
		_ = m.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked on in-flight Resolve")
	}
}

func TestManagerGetAfterClose(t *testing.T) {
	m := NewManager(&fakeResolver{}, WithRefreshInterval(0))
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := m.Get(context.Background(), "users"); !errors.Is(err, ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
}

func TestManagerInvalidServiceAndNil(t *testing.T) {
	m := NewManager(&fakeResolver{}, WithRefreshInterval(0))
	t.Cleanup(func() { _ = m.Close() })

	if _, err := m.Get(context.Background(), ""); !errors.Is(err, ErrInvalidService) {
		t.Fatalf("empty service: want ErrInvalidService, got %v", err)
	}

	var nilManager *Manager
	if _, err := nilManager.Get(context.Background(), "users"); err == nil {
		t.Fatal("nil manager Get must return an error")
	}
	if err := nilManager.Close(); err != nil {
		t.Fatalf("nil manager Close: %v", err)
	}
	nilManager.Watch("users") // no-op

	noResolver := NewManager(nil, WithRefreshInterval(0))
	t.Cleanup(func() { _ = noResolver.Close() })
	_, err := noResolver.Get(context.Background(), "users")
	if err == nil || !strings.Contains(err.Error(), "nil resolver") {
		t.Fatalf("want nil resolver error, got %v", err)
	}
}
