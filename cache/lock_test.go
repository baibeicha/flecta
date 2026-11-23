package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLocker — Locker с состоянием «занято/свободно» и счётчиками вызовов.
type fakeLocker struct {
	mu sync.Mutex

	held       bool
	acquireErr error
	onAcquire  func()

	acquires int
	granted  int
	releases int
	ttls     []time.Duration
}

func newFakeLocker() *fakeLocker { return &fakeLocker{} }

func (f *fakeLocker) Acquire(_ context.Context, _ string, ttl time.Duration) (func(), bool, error) {
	f.mu.Lock()
	f.acquires++
	f.ttls = append(f.ttls, ttl)
	if f.acquireErr != nil {
		err := f.acquireErr
		f.mu.Unlock()
		return nil, false, err
	}
	if f.held {
		f.mu.Unlock()
		return nil, false, nil
	}
	f.held = true
	f.granted++
	onAcquire := f.onAcquire
	f.mu.Unlock()

	// Пишем в кэш вне блокировки, как это сделал бы другой процесс.
	if onAcquire != nil {
		onAcquire()
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			f.mu.Lock()
			f.held = false
			f.releases++
			f.mu.Unlock()
		})
	}
	return release, true, nil
}

func (f *fakeLocker) counts() (acquires, releases int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.acquires, f.releases
}

func (f *fakeLocker) grantCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.granted
}

func TestLockedGetOrLoadHit(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	if err := SetJSON(ctx, c, "users:1", 42, time.Minute); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	locker := newFakeLocker()

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 0, nil
	})
	if err != nil || v != 42 {
		t.Fatalf("hit = %v, %v; want 42, nil", v, err)
	}
	if acquires, _ := locker.counts(); acquires != 0 {
		t.Fatalf("hit must not acquire the lock: %d acquisitions", acquires)
	}
	if loads.Load() != 0 {
		t.Fatalf("hit must not load: %d loads", loads.Load())
	}
}

func TestLockedGetOrLoadAcquires(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	locker := newFakeLocker()

	var loads atomic.Int32
	load := func(context.Context) (int, error) {
		loads.Add(1)
		return 42, nil
	}

	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, load)
	if err != nil || v != 42 {
		t.Fatalf("load = %v, %v; want 42, nil", v, err)
	}
	acquires, releases := locker.counts()
	if acquires != 1 || releases != 1 {
		t.Fatalf("acquires/releases = %d/%d, want 1/1", acquires, releases)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
	if _, ok, err := GetJSON[int](ctx, c, "users:1"); err != nil || !ok {
		t.Fatalf("value is not cached: %v %v", ok, err)
	}

	// Второй вызов — попадание, без блокировки и загрузки.
	if v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, load); err != nil || v != 42 {
		t.Fatalf("second call = %v, %v", v, err)
	}
	if acquires, _ := locker.counts(); acquires != 1 {
		t.Fatalf("hit after load acquired the lock: %d", acquires)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads after hit = %d, want 1", loads.Load())
	}
}

func TestLockedGetOrLoadRechecksAfterAcquire(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	locker := newFakeLocker()
	locker.onAcquire = func() {
		// Другой процесс успел записать значение до того, как мы взяли lock.
		if err := SetJSON(context.Background(), c, "users:1", 7, time.Minute); err != nil {
			t.Errorf("seed on acquire: %v", err)
		}
	}

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 0, nil
	})
	if err != nil || v != 7 {
		t.Fatalf("value = %v, %v; want cached 7", v, err)
	}
	if loads.Load() != 0 {
		t.Fatalf("value appeared under the lock, but load was called %d times", loads.Load())
	}
	if _, releases := locker.counts(); releases != 1 {
		t.Fatalf("releases = %d, want 1", releases)
	}
}

func TestLockedGetOrLoadConcurrentSingleLoad(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	locker := newFakeLocker()

	var loads atomic.Int32
	load := func(context.Context) (string, error) {
		loads.Add(1)
		time.Sleep(30 * time.Millisecond)
		return "value", nil
	}

	const goroutines = 20
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := LockedGetOrLoad(ctx, c, locker, "sf:key", time.Minute, load)
			if err != nil {
				errs <- err
				return
			}
			if v != "value" {
				errs <- errors.New("unexpected value")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call: %v", err)
	}

	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
	_, releases := locker.counts()
	if granted := locker.grantCount(); granted == 0 || granted != releases {
		t.Fatalf("granted/releases = %d/%d, want equal and positive", granted, releases)
	}
}

func TestLockedGetOrLoadWaiter(t *testing.T) {
	c := newFakeCache()
	locker := newFakeLocker()
	locker.held = true // блокировку держит другой процесс

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = SetJSON(context.Background(), c, "users:1", 11, time.Minute)
	}()

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 0, nil
	})
	if err != nil || v != 11 {
		t.Fatalf("waiter = %v, %v; want 11, nil", v, err)
	}
	if loads.Load() != 0 {
		t.Fatalf("waiter must return the value written by the lock owner, loads = %d", loads.Load())
	}
}

func TestLockedGetOrLoadFailOpenOnContext(t *testing.T) {
	c := newFakeCache()
	locker := newFakeLocker()
	locker.held = true

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 9, nil
	})
	if err != nil || v != 9 {
		t.Fatalf("fail-open = %v, %v; want 9, nil", v, err)
	}
	if loads.Load() != 1 {
		t.Fatalf("fail-open loads = %d, want 1", loads.Load())
	}
}

func TestLockedGetOrLoadFailOpenOnAcquireError(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	boom := errors.New("lock backend is down")
	locker := newFakeLocker()
	locker.acquireErr = boom

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 5, nil
	})
	if err != nil || v != 5 {
		t.Fatalf("fail-open = %v, %v; want 5, nil", v, err)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
	if _, releases := locker.counts(); releases != 0 {
		t.Fatalf("failed acquire must not release: %d", releases)
	}
	if _, ok, err := GetJSON[int](ctx, c, "users:1"); err != nil || !ok {
		t.Fatalf("fail-open value is not cached: %v %v", ok, err)
	}
}

func TestLockedGetOrLoadLoadErrorReleases(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	locker := newFakeLocker()
	boom := errors.New("load failed")

	_, err := LockedGetOrLoad[int](ctx, c, locker, "users:1", time.Minute, func(context.Context) (int, error) {
		return 0, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want load error", err)
	}
	if _, releases := locker.counts(); releases != 1 {
		t.Fatalf("release on load error = %d, want 1", releases)
	}
	if _, ok, err := GetJSON[int](ctx, c, "users:1"); err != nil || ok {
		t.Fatalf("failed load must not be cached: %v %v", ok, err)
	}
}

func TestLockedGetOrLoadWithoutLocker(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()

	var loads atomic.Int32
	v, err := LockedGetOrLoad(ctx, c, nil, "users:1", time.Minute, func(context.Context) (int, error) {
		loads.Add(1)
		return 3, nil
	})
	if err != nil || v != 3 {
		t.Fatalf("without locker = %v, %v; want 3, nil", v, err)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
}

func TestLockedGetOrLoadPassesTTL(t *testing.T) {
	ctx := t.Context()
	c := newFakeCache()
	locker := newFakeLocker()

	if _, err := LockedGetOrLoad(ctx, c, locker, "users:1", 3*time.Minute, func(context.Context) (int, error) {
		return 1, nil
	}); err != nil {
		t.Fatalf("load: %v", err)
	}
	locker.mu.Lock()
	defer locker.mu.Unlock()
	if len(locker.ttls) != 1 || locker.ttls[0] != 3*time.Minute {
		t.Fatalf("lock ttl = %v, want 3m", locker.ttls)
	}
}
