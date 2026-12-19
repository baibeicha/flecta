package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCache struct {
	mu   sync.Mutex
	data map[string][]byte
	vers map[string]uint64
	gets int
}

func newFakeCache() *fakeCache {
	return &fakeCache{data: map[string][]byte{}, vers: map[string]uint64{}}
}

func (f *fakeCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	v, ok := f.data[key]
	return v, ok, nil
}

func (f *fakeCache) Set(_ context.Context, key string, val []byte, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[key] = val
	return nil
}

func (f *fakeCache) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, key)
	return nil
}

func (f *fakeCache) Version(_ context.Context, tag string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vers[tag], nil
}

func (f *fakeCache) Bump(_ context.Context, tags ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tag := range tags {
		f.vers[tag]++
	}
	return nil
}

func TestKeyAndHashKey(t *testing.T) {
	if got := Key("users", "by_id", "42"); got != "users:by_id:42" {
		t.Fatalf("key: %s", got)
	}
	a := HashKey("q", "SELECT 1", map[string]any{"b": 2, "a": 1})
	b := HashKey("q", "SELECT 1", map[string]any{"a": 1, "b": 2})
	if a != b {
		t.Fatalf("hash must be stable: %s != %s", a, b)
	}
	if a == HashKey("q", "SELECT 2", map[string]any{"a": 1, "b": 2}) {
		t.Fatal("different queries must differ")
	}
	if NamespaceOf(a) != "q" {
		t.Fatalf("namespace: %s", NamespaceOf(a))
	}
}

func TestJSONAndGetOrLoad(t *testing.T) {
	ctx := context.Background()
	c := newFakeCache()

	var loads atomic.Int32
	load := func(context.Context) (int, error) {
		loads.Add(1)
		return 42, nil
	}

	v, err := GetOrLoad[int](ctx, c, "n:answer", time.Minute, load)
	if err != nil || v != 42 {
		t.Fatalf("first load: %v %v", v, err)
	}
	v, err = GetOrLoad[int](ctx, c, "n:answer", time.Minute, load)
	if err != nil || v != 42 {
		t.Fatalf("second load: %v %v", v, err)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d", loads.Load())
	}
}

func TestGetOrLoadSingleflight(t *testing.T) {
	ctx := context.Background()
	c := newFakeCache()

	var loads atomic.Int32
	load := func(context.Context) (string, error) {
		loads.Add(1)
		time.Sleep(20 * time.Millisecond)
		return "value", nil
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := GetOrLoad[string](ctx, c, "sf:key", time.Minute, load)
			if err != nil || v != "value" {
				t.Errorf("load: %v %v", v, err)
			}
		}()
	}
	wg.Wait()

	if loads.Load() != 1 {
		t.Fatalf("singleflight load calls = %d", loads.Load())
	}
}

func TestGetOrLoadError(t *testing.T) {
	boom := errors.New("boom")
	_, err := GetOrLoad[int](context.Background(), newFakeCache(), "err:key", time.Minute,
		func(context.Context) (int, error) { return 0, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
}

func TestVersionedKey(t *testing.T) {
	ctx := context.Background()
	c := newFakeCache()
	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	key, err := VersionedKey(ctx, c, []string{"users"}, "by_id:1")
	if err != nil {
		t.Fatal(err)
	}
	if key != "users:v1:by_id:1" {
		t.Fatalf("key: %s", key)
	}
	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	key2, _ := VersionedKey(ctx, c, []string{"users"}, "by_id:1")
	if key2 != "users:v2:by_id:1" {
		t.Fatalf("key2: %s", key2)
	}
}

func TestVersionCacheTTL(t *testing.T) {
	ctx := context.Background()
	base := newFakeCache()
	vc := NewVersionCache(base, time.Second).(*VersionCache)

	now := time.Unix(1000, 0)
	vc.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		if _, err := vc.Version(ctx, "users"); err != nil {
			t.Fatal(err)
		}
	}
	if base.gets != 0 { // версия не через Get, проверяем счётчик вызовов через vers
		t.Fatal("unexpected Get calls")
	}

	// версия закэширована: bump в бэкенде напрямую не виден
	if err := base.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	if v, _ := vc.Version(ctx, "users"); v != 0 {
		t.Fatalf("cached version = %d, want 0", v)
	}

	// через Bump обёртки — видно сразу
	if err := vc.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	if v, _ := vc.Version(ctx, "users"); v != 2 {
		t.Fatalf("after bump = %d, want 2", v)
	}

	// истечение локального кэша
	now = now.Add(2 * time.Second)
	if v, _ := vc.Version(ctx, "users"); v != 2 {
		t.Fatalf("after ttl = %d", v)
	}
}

func TestObserverEvents(t *testing.T) {
	var got []Event
	var mu sync.Mutex
	RegisterObserver(ObserverFunc(func(_ context.Context, ev Event) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, ev)
	}))

	ctx := context.Background()
	c := newFakeCache()
	if _, err := GetOrLoad[int](ctx, c, "obs:key", time.Minute, func(context.Context) (int, error) { return 1, nil }); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, ev := range got {
		if ev.Op == "load" && ev.Namespace == "obs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("load event missing: %+v", got)
	}
}

func TestSingleflightForget(t *testing.T) {
	c := newFakeCache()
	started := make(chan struct{})
	release := make(chan struct{})

	var loads atomic.Int32
	done1 := make(chan int, 1)
	go func() {
		v, err := GetOrLoad[int](context.Background(), c, "sf:forget", time.Minute, func(context.Context) (int, error) {
			n := int(loads.Add(1))
			if n == 1 {
				close(started)
				<-release
			}
			return n, nil
		})
		if err != nil {
			t.Errorf("first load: %v", err)
		}
		done1 <- v
	}()

	<-started
	ForgetFlight("sf:forget")

	v2, err := GetOrLoad[int](context.Background(), c, "sf:forget", time.Minute, func(context.Context) (int, error) {
		return int(loads.Add(1)), nil
	})
	if err != nil {
		t.Fatalf("second load after ForgetFlight: %v", err)
	}
	if v2 != 2 {
		t.Fatalf("second load = %d, want 2", v2)
	}
	close(release)
	if v1 := <-done1; v1 != 1 {
		t.Fatalf("first load = %d, want 1", v1)
	}
}

func TestSingleflightPanicDoesNotDeadlockWaiters(t *testing.T) {
	c := newFakeCache()
	started := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)

	var leaderPanicked atomic.Bool
	go func() {
		defer wg.Done()
		defer func() {
			if recover() != nil {
				leaderPanicked.Store(true)
			}
		}()
		_, _ = GetOrLoad[int](context.Background(), c, "sf:panic", time.Minute, func(context.Context) (int, error) {
			close(started)
			<-release
			panic("boom")
		})
	}()

	<-started
	var waiterPanicked atomic.Bool
	go func() {
		defer wg.Done()
		defer func() {
			if recover() != nil {
				waiterPanicked.Store(true)
			}
		}()
		_, _ = GetOrLoad[int](context.Background(), c, "sf:panic", time.Minute, func(context.Context) (int, error) {
			return 99, nil
		})
	}()

	// Give waiter a moment to block on the in-flight call, then trigger panic.
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	if !leaderPanicked.Load() || !waiterPanicked.Load() {
		t.Fatalf("leaderPanicked=%v waiterPanicked=%v, want both true", leaderPanicked.Load(), waiterPanicked.Load())
	}

	// Subsequent call must succeed normally after panic cleanup.
	v, err := GetOrLoad[int](context.Background(), c, "sf:panic", time.Minute, func(context.Context) (int, error) {
		return 42, nil
	})
	if err != nil || v != 42 {
		t.Fatalf("post-panic load = (%d, %v), want (42, nil)", v, err)
	}
}

func TestSingleflightWaiterContextCancel(t *testing.T) {
	c := newFakeCache()
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	go func() {
		_, _ = GetOrLoad[int](context.Background(), c, "sf:ctx", time.Minute, func(context.Context) (int, error) {
			close(started)
			<-release
			return 1, nil
		})
	}()

	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := GetOrLoad[int](ctx, c, "sf:ctx", time.Minute, func(context.Context) (int, error) {
		return 2, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err = %v, want context.DeadlineExceeded", err)
	}
}

func TestGetOrLoadLeaderCancelDoesNotFailWaiter(t *testing.T) {
	c := newFakeCache()
	started := make(chan struct{})
	release := make(chan struct{})

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	errA := make(chan error, 1)
	go func() {
		_, err := GetOrLoad[string](ctxA, c, "sf:leader-cancel", time.Minute, func(loadCtx context.Context) (string, error) {
			close(started)
			<-release
			if err := loadCtx.Err(); err != nil {
				return "", err
			}
			return "loaded-ok", nil
		})
		errA <- err
	}()

	<-started

	resB := make(chan string, 1)
	errB := make(chan error, 1)
	go func() {
		v, err := GetOrLoad[string](context.Background(), c, "sf:leader-cancel", time.Minute, func(context.Context) (string, error) {
			return "unexpected-second-load", nil
		})
		resB <- v
		errB <- err
	}()

	// Give caller B a moment to join the in-flight singleflight call.
	time.Sleep(15 * time.Millisecond)
	cancelA()
	close(release)

	if err := <-errA; err != nil {
		t.Fatalf("caller A err = %v, want nil", err)
	}
	if err := <-errB; err != nil {
		t.Fatalf("caller B err = %v, want nil", err)
	}
	if got := <-resB; got != "loaded-ok" {
		t.Fatalf("caller B value = %q, want %q", got, "loaded-ok")
	}
}

func TestFlightIsolation(t *testing.T) {
	a, b := newFakeCache(), newFakeCache()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ready, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = GetOrLoad(ctx, a, "same", time.Minute, func(context.Context) (int, error) { close(ready); <-release; return 1, nil })
	}()
	<-ready
	defer func() { close(release); <-done }()
	v, e := GetOrLoad(ctx, b, "same", time.Minute, func(context.Context) (int, error) { return 2, nil })
	if e != nil || v != 2 {
		t.Fatal(v, e)
	}
	w, e := GetOrLoad(ctx, a, "same", time.Minute, func(context.Context) (string, error) { return "ok", nil })
	if e != nil || w != "ok" {
		t.Fatal(w, e)
	}
}
