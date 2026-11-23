package oidc

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestMemoryStateStoreOneTime проверяет O-06: запись одноразовая, Take удаляет
// её, а пустой id не принимается.
func TestMemoryStateStoreOneTime(t *testing.T) {
	store := NewMemoryStateStore()
	ctx := context.Background()

	if err := store.Put(ctx, "id-1", State{Nonce: "n", Verifier: "v"}, StateTTL); err != nil {
		t.Fatalf("Put: %v", err)
	}
	st, err := store.Take(ctx, "id-1")
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if st.Nonce != "n" || st.Verifier != "v" || st.CreatedAt.IsZero() {
		t.Fatalf("Take returned %+v", st)
	}
	if _, err := store.Take(ctx, "id-1"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("second Take: %v, want ErrStateNotFound", err)
	}

	if err := store.Put(ctx, "", State{}, StateTTL); err == nil {
		t.Fatal("Put with empty id must fail")
	}
}

// TestMemoryStateStoreTTL проверяет, что запись живёт ровно ttl.
func TestMemoryStateStoreTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &MemoryStateStore{now: func() time.Time { return now }}
	ctx := context.Background()

	if err := store.Put(ctx, "id", State{Nonce: "n"}, StateTTL); err != nil {
		t.Fatalf("Put: %v", err)
	}
	now = now.Add(StateTTL - time.Second)
	if _, err := store.Take(ctx, "id"); err != nil {
		t.Fatalf("Take before ttl: %v", err)
	}

	if err := store.Put(ctx, "id-2", State{}, StateTTL); err != nil {
		t.Fatalf("Put: %v", err)
	}
	now = now.Add(StateTTL)
	if _, err := store.Take(ctx, "id-2"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("Take after ttl: %v, want ErrStateNotFound", err)
	}

	// Истёкшие записи чистятся при следующем Put, а не копятся.
	if err := store.Put(ctx, "id-3", State{}, StateTTL); err != nil {
		t.Fatalf("Put: %v", err)
	}
	store.mu.Lock()
	size := len(store.m)
	store.mu.Unlock()
	if size != 1 {
		t.Fatalf("stale entries are not purged: %d", size)
	}
}

// TestMemoryStateStoreDefaultTTL проверяет, что неположительный ttl
// заменяется на StateTTL.
func TestMemoryStateStoreDefaultTTL(t *testing.T) {
	now := time.Unix(2000, 0)
	store := &MemoryStateStore{now: func() time.Time { return now }}
	ctx := context.Background()

	if err := store.Put(ctx, "id", State{}, 0); err != nil {
		t.Fatalf("Put: %v", err)
	}
	now = now.Add(StateTTL - time.Second)
	if _, err := store.Take(ctx, "id"); err != nil {
		t.Fatalf("Take: %v", err)
	}
}
