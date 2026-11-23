package memory_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/cache/memory"
)

// ─── базовый контракт cache.Cache ────────────────────────────────────────

func TestGetSetDelete(t *testing.T) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 8, DefaultTTL: time.Minute})

	val := []byte("payload")
	if err := c.Set(ctx, "users:v1:1", val, time.Minute); err != nil {
		t.Fatal(err)
	}
	// Set копирует значение: мутация исходного буфера не видна кэшу.
	val[0] = 'X'

	got, ok, err := c.Get(ctx, "users:v1:1")
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if string(got) != "payload" {
		t.Fatalf("value = %q, want payload", got)
	}

	// Get тоже отдаёт копию: правка результата не портит хранилище.
	got[0] = 'Y'
	if again, ok, _ := c.Get(ctx, "users:v1:1"); !ok || string(again) != "payload" {
		t.Fatalf("cached value was mutated: %q ok=%v", again, ok)
	}

	if err := c.Delete(ctx, "users:v1:1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get(ctx, "users:v1:1"); ok {
		t.Fatal("key must be gone after Delete")
	}
	// Повторный Delete отсутствующего ключа — не ошибка.
	if err := c.Delete(ctx, "users:v1:1"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	if c.Len() != 0 {
		t.Fatalf("len after delete = %d", c.Len())
	}
}

func TestSetOverwrites(t *testing.T) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 2})

	if err := c.Set(ctx, "k", []byte("one"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, "k", []byte("two"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 1 {
		t.Fatalf("len = %d, want 1", c.Len())
	}
	if v, ok, _ := c.Get(ctx, "k"); !ok || string(v) != "two" {
		t.Fatalf("value = %q ok=%v, want two", v, ok)
	}
}

func TestLRUEviction(t *testing.T) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 2, DefaultTTL: time.Minute})

	for _, k := range []string{"a", "b"} {
		if err := c.Set(ctx, k, []byte(k), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	// Обращение к "a" делает её самой свежей, поэтому хвост — "b".
	if _, ok, _ := c.Get(ctx, "a"); !ok {
		t.Fatal("a must be present")
	}
	if err := c.Set(ctx, "c", []byte("c"), time.Minute); err != nil {
		t.Fatal(err)
	}

	if c.Len() != 2 {
		t.Fatalf("len = %d, want 2", c.Len())
	}
	if _, ok, _ := c.Get(ctx, "b"); ok {
		t.Fatal("b must be evicted as least recently used")
	}
	for _, k := range []string{"a", "c"} {
		if v, ok, _ := c.Get(ctx, k); !ok || string(v) != k {
			t.Fatalf("%s must survive: %q ok=%v", k, v, ok)
		}
	}
}

func TestVersionsAndBump(t *testing.T) {
	ctx := context.Background()
	c := memory.New(nil)

	if v, err := c.Version(ctx, "users"); err != nil || v != 0 {
		t.Fatalf("initial version = %d err=%v, want 0", v, err)
	}
	if err := c.Bump(ctx, "users", "posts"); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"users", "posts"} {
		if v, _ := c.Version(ctx, tag); v != 1 {
			t.Fatalf("%s version = %d, want 1", tag, v)
		}
	}

	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	// Повтор тега в одном вызове — отдельный инкремент.
	if err := c.Bump(ctx, "users", "users"); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Version(ctx, "users"); v != 4 {
		t.Fatalf("users version = %d, want 4", v)
	}
	if v, _ := c.Version(ctx, "unknown"); v != 0 {
		t.Fatalf("unknown version = %d, want 0", v)
	}
}

// ─── дефолты ─────────────────────────────────────────────────────────────

func TestDefaults(t *testing.T) {
	ctx := context.Background()
	// nil, нулевая и отрицательная секции дают одинаковые дефолты.
	for name, cfg := range map[string]*memory.Section{
		"nil":      nil,
		"zero":     {},
		"negative": {MaxEntries: -1, DefaultTTL: -time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			c := memory.New(cfg)
			// ttl 0 -> DefaultTTL: запись читается сразу после Set.
			if err := c.Set(ctx, "k", []byte("v"), 0); err != nil {
				t.Fatal(err)
			}
			if v, ok, _ := c.Get(ctx, "k"); !ok || string(v) != "v" {
				t.Fatalf("get: %q ok=%v", v, ok)
			}
			// MaxEntries по умолчанию — 10000: 10001-я запись вытесняет первую.
			for i := 0; i < 10001; i++ {
				if err := c.Set(ctx, fmt.Sprintf("k%d", i), []byte("v"), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			if c.Len() != 10000 {
				t.Fatalf("len = %d, want 10000", c.Len())
			}
			if _, ok, _ := c.Get(ctx, "k"); ok {
				t.Fatal("oldest key must be evicted")
			}
		})
	}
}

// ─── конкурентный доступ ─────────────────────────────────────────────────

func TestConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 64, DefaultTTL: time.Minute})

	const (
		workers = 8
		ops     = 200
	)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			key := fmt.Sprintf("k%d", w%4)
			for i := 0; i < ops; i++ {
				switch i % 5 {
				case 0:
					_ = c.Set(ctx, key, []byte("v"), time.Minute)
				case 1:
					_, _, _ = c.Get(ctx, key)
				case 2:
					_ = c.Delete(ctx, key)
				case 3:
					_, _ = c.Version(ctx, "users")
				default:
					_ = c.Bump(ctx, "users")
				}
			}
		}(w)
	}
	wg.Wait()

	if c.Len() > 64 {
		t.Fatalf("len = %d, want <= 64", c.Len())
	}
}

// ─── наблюдатели ─────────────────────────────────────────────────────────

func TestObserverEvents(t *testing.T) {
	var mu sync.Mutex
	var events []cache.Event
	cache.RegisterObserver(cache.ObserverFunc(func(_ context.Context, ev cache.Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev)
	}))

	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 4, DefaultTTL: time.Minute})

	_ = c.Set(ctx, "users:v1:1", []byte("v"), time.Minute)
	_, _, _ = c.Get(ctx, "users:v1:1")   // hit
	_, _, _ = c.Get(ctx, "users:v1:404") // miss
	_ = c.Delete(ctx, "users:v1:1")
	_ = c.Bump(ctx, "users")

	mu.Lock()
	defer mu.Unlock()
	seen := make(map[string]cache.Event, len(events))
	for _, ev := range events {
		seen[ev.Op+"/"+ev.Result] = ev
	}
	for _, want := range []string{"get/hit", "get/miss", "set/ok", "delete/ok", "bump/ok"} {
		ev, ok := seen[want]
		if !ok {
			t.Fatalf("event %s missing, got %+v", want, events)
		}
		if ev.Namespace != "users" {
			t.Fatalf("event %s namespace = %q, want users", want, ev.Namespace)
		}
	}
}

// ─── регистрация в flecta ────────────────────────────────────────────────

func TestEnableIdempotentAndResolve(t *testing.T) {
	// Повторные вызовы не должны паниковать или регистрировать секцию дважды.
	memory.Enable()
	memory.Enable()
	memory.Enable()

	ctx := context.Background()
	app := flecta.New(
		flecta.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		flecta.Set("flecta.cache.memory.max_entries", 2),
		flecta.Set("flecta.cache.memory.default_ttl", "1m"),
	)
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	c, err := app.Container().Resolve[*memory.Cache]()
	if err != nil {
		t.Fatalf("resolve *memory.Cache: %v", err)
	}
	if err := c.Set(ctx, "a", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(ctx, "a"); !ok || string(v) != "1" {
		t.Fatalf("get: %q ok=%v", v, ok)
	}

	// max_entries=2 из конфига: третья запись вытесняет первую.
	if err := c.Set(ctx, "b", []byte("2"), 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, "c", []byte("3"), 0); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 2 {
		t.Fatalf("len = %d, want 2 (max_entries from config)", c.Len())
	}
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("a must be evicted")
	}
}
