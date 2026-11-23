package storeredis

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type revokerFake struct {
	mu   sync.Mutex
	vals map[string]time.Time
}

func (f *revokerFake) Set(ctx context.Context, key string, _ any, exp time.Duration) *redis.StatusCmd {
	f.mu.Lock()
	if f.vals == nil {
		f.vals = map[string]time.Time{}
	}
	f.vals[key] = time.Now().Add(exp)
	f.mu.Unlock()
	cmd := redis.NewStatusCmd(ctx)
	cmd.SetVal("OK")
	return cmd
}

func (f *revokerFake) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	f.mu.Lock()
	n := int64(0)
	for _, k := range keys {
		if _, ok := f.vals[k]; ok {
			delete(f.vals, k)
			n++
		}
	}
	f.mu.Unlock()
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(n)
	return cmd
}

func (f *revokerFake) Exists(ctx context.Context, keys ...string) *redis.IntCmd {
	f.mu.Lock()
	n := int64(0)
	for _, k := range keys {
		if exp, ok := f.vals[k]; ok {
			if time.Now().Before(exp) {
				n++
			} else {
				delete(f.vals, k)
			}
		}
	}
	f.mu.Unlock()
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(n)
	return cmd
}

func TestRevoker(t *testing.T) {
	ctx := context.Background()
	f := &revokerFake{}
	r := NewRevoker(f)

	if revoked, err := r.Revoked(ctx, "unknown"); err != nil || revoked {
		t.Fatalf("unknown: %v %v", revoked, err)
	}
	if err := r.Revoke(ctx, "jti-1", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if revoked, err := r.Revoked(ctx, "jti-1"); err != nil || !revoked {
		t.Fatalf("revoked: %v %v", revoked, err)
	}

	// Истёкший jti удаляется, а не пишется с отрицательным TTL.
	f.vals["flecta:auth:revoked:old"] = time.Now().Add(-time.Minute)
	if err := r.Revoke(ctx, "old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.vals["flecta:auth:revoked:old"]; ok {
		t.Fatal("expired jti must be deleted")
	}

	custom := NewRevoker(f, WithRevokerPrefix("custom:"))
	if err := custom.Revoke(ctx, "jti-2", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.vals["custom:jti-2"]; !ok {
		t.Fatal("custom prefix not applied")
	}
}

func TestRevokerEmptyJTI(t *testing.T) {
	r := NewRevoker(&revokerFake{})
	if err := r.Revoke(context.Background(), "", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if revoked, err := r.Revoked(context.Background(), ""); err != nil || revoked {
		t.Fatalf("empty jti: %v %v", revoked, err)
	}
}

func TestRevokerSharedBetweenInstances(t *testing.T) {
	ctx := context.Background()
	f := &revokerFake{}
	replica1 := NewRevoker(f)
	replica2 := NewRevoker(f)

	if err := replica1.Revoke(ctx, "shared-jti", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	revoked, err := replica2.Revoked(ctx, "shared-jti")
	if err != nil || !revoked {
		t.Fatalf("second replica must see revocation: %v %v", revoked, err)
	}
}
