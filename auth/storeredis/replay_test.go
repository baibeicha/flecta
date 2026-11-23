package storeredis_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth/storeredis"
	"github.com/redis/go-redis/v9"
)

var _ storeredis.ReplayClient = (*fakeReplayClient)(nil)

// replayCall — запомненные аргументы SetNX.
type replayCall struct {
	key        string
	value      any
	expiration time.Duration
}

// fakeReplayClient — ReplayClient с настоящей семантикой SET NX: первый
// SetNX по ключу проходит, повторный — нет. Запоминает вызовы.
type fakeReplayClient struct {
	mu    sync.Mutex
	keys  map[string]bool
	calls []replayCall
	err   error
}

func (f *fakeReplayClient) SetNX(_ context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, replayCall{key: key, value: value, expiration: expiration})
	if f.err != nil {
		return redis.NewBoolResult(false, f.err)
	}
	if f.keys == nil {
		f.keys = make(map[string]bool)
	}
	if f.keys[key] {
		return redis.NewBoolResult(false, nil)
	}
	f.keys[key] = true
	return redis.NewBoolResult(true, nil)
}

// lastCall возвращает последний записанный вызов SetNX.
func (f *fakeReplayClient) lastCall(t *testing.T) replayCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("SetNX was not called")
	}
	return f.calls[len(f.calls)-1]
}

// callCount возвращает число вызовов SetNX.
func (f *fakeReplayClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// setErr задаёт ошибку следующих вызовов SetNX.
func (f *fakeReplayClient) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// TestReplaySeenFirstThenReplay: первый jti — новый, второй — повтор.
func TestReplaySeenFirstThenReplay(t *testing.T) {
	f := &fakeReplayClient{}
	c := storeredis.NewReplayCache(f)
	ctx := context.Background()

	seen, err := c.Seen(ctx, "jti-1", time.Minute)
	if err != nil {
		t.Fatalf("first Seen: %v", err)
	}
	if seen {
		t.Error("first Seen = true, want false")
	}

	seen, err = c.Seen(ctx, "jti-1", time.Minute)
	if err != nil {
		t.Fatalf("second Seen: %v", err)
	}
	if !seen {
		t.Error("second Seen = false, want true (replay)")
	}

	// Другой jti снова считается новым.
	if seen, err = c.Seen(ctx, "jti-2", time.Minute); err != nil {
		t.Fatalf("Seen(jti-2): %v", err)
	}
	if seen {
		t.Error("Seen(jti-2) = true, want false")
	}

	if got := f.callCount(); got != 3 {
		t.Errorf("SetNX calls = %d, want 3", got)
	}
}

// TestReplayKeyAndTTL: ключ — префикс+jti, TTL — заданный (или дефолтный).
func TestReplayKeyAndTTL(t *testing.T) {
	tests := []struct {
		name    string
		opts    []storeredis.ReplayOption
		ttl     time.Duration
		wantKey string
		wantTTL time.Duration
	}{
		{
			name:    "explicit ttl",
			ttl:     time.Minute,
			wantKey: "flecta:dpop:jti:jti-1",
			wantTTL: time.Minute,
		},
		{
			name:    "zero ttl uses default",
			ttl:     0,
			wantKey: "flecta:dpop:jti:jti-1",
			wantTTL: storeredis.DefaultReplayTTL,
		},
		{
			name:    "negative ttl uses default",
			ttl:     -time.Second,
			wantKey: "flecta:dpop:jti:jti-1",
			wantTTL: storeredis.DefaultReplayTTL,
		},
		{
			name:    "custom prefix",
			opts:    []storeredis.ReplayOption{storeredis.WithReplayPrefix("app:dpop:")},
			ttl:     5 * time.Minute,
			wantKey: "app:dpop:jti-1",
			wantTTL: 5 * time.Minute,
		},
		{
			name:    "empty prefix",
			opts:    []storeredis.ReplayOption{storeredis.WithReplayPrefix("")},
			ttl:     time.Minute,
			wantKey: "jti-1",
			wantTTL: time.Minute,
		},
		{
			name:    "nil option is ignored",
			opts:    []storeredis.ReplayOption{nil},
			ttl:     time.Minute,
			wantKey: "flecta:dpop:jti:jti-1",
			wantTTL: time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeReplayClient{}
			c := storeredis.NewReplayCache(f, tt.opts...)

			if _, err := c.Seen(context.Background(), "jti-1", tt.ttl); err != nil {
				t.Fatalf("Seen: %v", err)
			}
			call := f.lastCall(t)
			if call.key != tt.wantKey {
				t.Errorf("key = %q, want %q", call.key, tt.wantKey)
			}
			if call.expiration != tt.wantTTL {
				t.Errorf("expiration = %v, want %v", call.expiration, tt.wantTTL)
			}
			if call.value != "1" {
				t.Errorf("value = %v, want %q", call.value, "1")
			}
			if got, want := f.callCount(), 1; got != want {
				t.Errorf("SetNX calls = %d, want %d", got, want)
			}
		})
	}
}

// TestReplayEmptyJTI: пустой идентификатор — ошибка без обращения к Redis.
func TestReplayEmptyJTI(t *testing.T) {
	f := &fakeReplayClient{}
	c := storeredis.NewReplayCache(f)

	seen, err := c.Seen(context.Background(), "", time.Minute)
	if err == nil {
		t.Fatal("Seen(\"\") = nil error, want error")
	}
	if seen {
		t.Error("Seen(\"\") = true, want false")
	}
	if got := f.callCount(); got != 0 {
		t.Errorf("SetNX called %d times for an empty jti, want 0", got)
	}
}

// TestReplayClientError: ошибка прокидывается, а не трактуется как «новый jti».
func TestReplayClientError(t *testing.T) {
	boom := errors.New("connection reset by peer")
	f := &fakeReplayClient{}
	f.setErr(boom)

	seen, err := storeredis.NewReplayCache(f).Seen(context.Background(), "jti-1", time.Minute)
	if !errors.Is(err, boom) {
		t.Fatalf("Seen error = %v, want wrapped %v", err, boom)
	}
	if seen {
		t.Error("Seen = true on client error, want false")
	}
	if !strings.Contains(err.Error(), "jti-1") {
		t.Errorf("error %q does not mention the jti key", err)
	}
}

// TestReplayNilClient: без клиента кэш не паникует, а возвращает ошибку.
func TestReplayNilClient(t *testing.T) {
	var nilCache *storeredis.ReplayCache
	if _, err := nilCache.Seen(context.Background(), "jti-1", time.Minute); err == nil {
		t.Error("nil ReplayCache.Seen = nil error, want error")
	}

	c := storeredis.NewReplayCache(nil)
	if _, err := c.Seen(context.Background(), "jti-1", time.Minute); err == nil {
		t.Error("NewReplayCache(nil).Seen = nil error, want error")
	}
}

// TestReplayConcurrent: при гонке ровно один вызов видит jti впервые,
// остальные получают «повтор» (атомарность SET NX).
func TestReplayConcurrent(t *testing.T) {
	f := &fakeReplayClient{}
	c := storeredis.NewReplayCache(f)

	const goroutines = 64
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		fresh int
	)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen, err := c.Seen(context.Background(), "jti-1", time.Minute)
			if err != nil {
				t.Errorf("Seen: %v", err)
				return
			}
			if !seen {
				mu.Lock()
				fresh++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if fresh != 1 {
		t.Errorf("new jti seen by %d goroutines, want exactly 1", fresh)
	}
	if got := f.callCount(); got != goroutines {
		t.Errorf("SetNX calls = %d, want %d", got, goroutines)
	}
}

// TestReplayDefaults фиксирует контракт значений по умолчанию.
func TestReplayDefaults(t *testing.T) {
	if storeredis.DefaultReplayPrefix != "flecta:dpop:jti:" {
		t.Errorf("DefaultReplayPrefix = %q, want %q", storeredis.DefaultReplayPrefix, "flecta:dpop:jti:")
	}
	if storeredis.DefaultReplayTTL != 10*time.Minute {
		t.Errorf("DefaultReplayTTL = %v, want 10m", storeredis.DefaultReplayTTL)
	}

	f := &fakeReplayClient{}
	c := storeredis.NewReplayCache(f)
	if _, err := c.Seen(context.Background(), "abc", 0); err != nil {
		t.Fatalf("Seen: %v", err)
	}
	call := f.lastCall(t)
	if want := "flecta:dpop:jti:abc"; call.key != want {
		t.Errorf("key = %q, want %q", call.key, want)
	}
	if call.expiration != storeredis.DefaultReplayTTL {
		t.Errorf("expiration = %v, want %v", call.expiration, storeredis.DefaultReplayTTL)
	}
}

// TestReplayKeysDoNotCollide: разные jti — разные ключи, повторы независимы.
func TestReplayKeysDoNotCollide(t *testing.T) {
	f := &fakeReplayClient{}
	c := storeredis.NewReplayCache(f)
	ctx := context.Background()

	for _, jti := range []string{"a", "b", "c"} {
		if seen, err := c.Seen(ctx, jti, time.Minute); err != nil || seen {
			t.Fatalf("Seen(%q) = (%v, %v), want (false, nil)", jti, seen, err)
		}
	}
	for _, jti := range []string{"a", "b", "c"} {
		if seen, err := c.Seen(ctx, jti, time.Minute); err != nil || !seen {
			t.Fatalf("repeated Seen(%q) = (%v, %v), want (true, nil)", jti, seen, err)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for _, call := range f.calls {
		keys = append(keys, call.key)
	}
	want := []string{
		"flecta:dpop:jti:a", "flecta:dpop:jti:b", "flecta:dpop:jti:c",
		"flecta:dpop:jti:a", "flecta:dpop:jti:b", "flecta:dpop:jti:c",
	}
	if !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
}
