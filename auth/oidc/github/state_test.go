package github

import (
	"context"
	"testing"
	"time"
)

func TestMemoryStateStore(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStateStore()
	now := time.Now()
	s.now = func() time.Time { return now }

	st := State{State: "s", Verifier: "v", ExpiresAt: now.Add(time.Minute)}
	if err := s.Put(ctx, "id", st); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Take(ctx, "id")
	if err != nil || !ok || got.State != "s" || got.Verifier != "v" {
		t.Fatalf("Take = %+v %v %v", got, ok, err)
	}
	if _, ok, _ := s.Take(ctx, "id"); ok {
		t.Fatal("state must be one-time")
	}

	if err := s.Put(ctx, "expired", State{State: "x", ExpiresAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Take(ctx, "expired"); ok {
		t.Fatal("expired state must be a miss")
	}
}
