package memory

import (
	"context"
	"testing"
	"time"
)

// Тесты на TTL идут с управляемыми часами: newWithClock не экспортируется,
// поэтому они живут в package memory и не спят.

func TestTTLExpiryWithClock(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	c := newWithClock(&Section{MaxEntries: 8, DefaultTTL: time.Minute}, func() time.Time { return now })
	ctx := context.Background()

	if err := c.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get(ctx, "k"); !ok {
		t.Fatal("fresh entry must be a hit")
	}

	now = base.Add(59 * time.Second)
	if _, ok, _ := c.Get(ctx, "k"); !ok {
		t.Fatal("entry must live until ttl")
	}

	// На границе TTL запись уже истекла; Get удаляет её из LRU и map.
	now = base.Add(time.Minute)
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("expired entry must be a miss")
	}
	if c.Len() != 0 {
		t.Fatalf("expired entry must be removed, len = %d", c.Len())
	}

	// Повторный Set после истечения снова делает ключ читаемым.
	if err := c.Set(ctx, "k", []byte("v2"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(ctx, "k"); !ok || string(v) != "v2" {
		t.Fatalf("get after re-set: %q ok=%v", v, ok)
	}
}

func TestTTLZeroUsesSectionDefault(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	c := newWithClock(nil, func() time.Time { return now })
	ctx := context.Background()

	if c.max != defaultMaxEntries || c.ttl != defaultTTL {
		t.Fatalf("defaults: max=%d ttl=%v", c.max, c.ttl)
	}

	// ttl 0 -> DefaultTTL (5m из cache.DefaultTTL).
	if err := c.Set(ctx, "k", []byte("v"), 0); err != nil {
		t.Fatal(err)
	}
	now = base.Add(defaultTTL - time.Second)
	if _, ok, _ := c.Get(ctx, "k"); !ok {
		t.Fatal("entry must live until default ttl")
	}
	now = base.Add(defaultTTL)
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("entry must expire at default ttl")
	}
}

func TestNormalizeSection(t *testing.T) {
	c := New(&Section{MaxEntries: -1, DefaultTTL: -time.Hour})
	if c.max != defaultMaxEntries {
		t.Fatalf("max = %d, want %d", c.max, defaultMaxEntries)
	}
	if c.ttl != defaultTTL {
		t.Fatalf("ttl = %v, want %v", c.ttl, defaultTTL)
	}
	if c.now == nil || c.lru == nil || c.items == nil || c.versions == nil {
		t.Fatalf("constructor left fields uninitialized: %+v", c)
	}
}

func TestZeroValueCache(t *testing.T) {
	ctx := context.Background()
	var c Cache

	if c.Len() != 0 {
		t.Fatalf("len = %d, want 0", c.Len())
	}
	if v, err := c.Version(ctx, "users"); err != nil || v != 0 {
		t.Fatalf("version = %d err=%v, want 0", v, err)
	}
	if err := c.Set(ctx, "k", []byte("v"), 0); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(ctx, "k"); !ok || string(v) != "v" {
		t.Fatalf("get: %q ok=%v", v, ok)
	}
	if c.Len() != 1 {
		t.Fatalf("len = %d, want 1", c.Len())
	}
	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Version(ctx, "users"); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
}

func TestNilCache(t *testing.T) {
	ctx := context.Background()
	var c *Cache

	if _, ok, err := c.Get(ctx, "k"); ok || err != nil {
		t.Fatalf("nil get: ok=%v err=%v", ok, err)
	}
	if err := c.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatalf("nil set: %v", err)
	}
	if err := c.Delete(ctx, "k"); err != nil {
		t.Fatalf("nil delete: %v", err)
	}
	if v, err := c.Version(ctx, "k"); v != 0 || err != nil {
		t.Fatalf("nil version: %d %v", v, err)
	}
	if err := c.Bump(ctx, "k"); err != nil {
		t.Fatalf("nil bump: %v", err)
	}
	if c.Len() != 0 {
		t.Fatalf("nil len = %d", c.Len())
	}
}
