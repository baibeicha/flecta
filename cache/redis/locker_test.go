package redis_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	cacheredis "github.com/baibeicha/flecta/cache/redis"
)

// isReleaseScript отличает Lua-снятие блокировки от Lua-постановки.
func isReleaseScript(script string) bool {
	return strings.Contains(script, "DEL")
}

// ─── unit-тесты Locker (без сети) ───────────────────────────────────────

func TestNewLockerNilClient(t *testing.T) {
	release, ok, err := cacheredis.NewLocker(nil).Acquire(t.Context(), "users:1", time.Second)
	if err == nil {
		t.Fatal("nil client must fail")
	}
	if ok || release != nil {
		t.Fatalf("nil client returned ok=%v, release non-nil=%v", ok, release != nil)
	}
	if !strings.Contains(err.Error(), "nil client") {
		t.Fatalf("err = %v, want nil client", err)
	}
}

func TestLockerAcquire(t *testing.T) {
	f := &fakeClient{evalVal: int64(1)}
	locker := cacheredis.NewLocker(f)

	release, ok, err := locker.Acquire(t.Context(), "users:1", 0)
	if err != nil || !ok {
		t.Fatalf("acquire = %v, %v; want true, nil", ok, err)
	}
	if release == nil {
		t.Fatal("acquire must return release")
	}

	calls := f.evalCalls()
	wantKey := cacheredis.DefaultLockPrefix + "users:1"
	if len(calls) != 1 {
		t.Fatalf("eval calls = %d, want 1 (acquire)", len(calls))
	}
	if isReleaseScript(calls[0].script) {
		t.Fatalf("acquire script = %q, want SET NX", calls[0].script)
	}
	if len(calls[0].keys) != 1 || calls[0].keys[0] != wantKey {
		t.Fatalf("acquire keys = %v, want [%s]", calls[0].keys, wantKey)
	}
	if len(calls[0].args) != 2 {
		t.Fatalf("acquire args = %v, want [token ttl-ms]", calls[0].args)
	}
	token, ok := calls[0].args[0].(string)
	if !ok || token == "" {
		t.Fatalf("lock token = %v, want non-empty string", calls[0].args[0])
	}
	if ttlMS, ok := calls[0].args[1].(int64); !ok || ttlMS != cacheredis.DefaultLockTTL.Milliseconds() {
		t.Fatalf("lock ttl = %v, want %d ms", calls[0].args[1], cacheredis.DefaultLockTTL.Milliseconds())
	}

	release()

	calls = f.evalCalls()
	if len(calls) != 2 {
		t.Fatalf("eval calls after release = %d, want 2", len(calls))
	}
	rel := calls[1]
	if !isReleaseScript(rel.script) {
		t.Fatalf("release script = %q, want Lua DEL", rel.script)
	}
	if len(rel.keys) != 1 || rel.keys[0] != wantKey {
		t.Fatalf("release keys = %v, want [%s]", rel.keys, wantKey)
	}
	if len(rel.args) != 1 || rel.args[0] != token {
		t.Fatalf("release args = %v, want [%s]", rel.args, token)
	}
}

func TestLockerBusy(t *testing.T) {
	f := &fakeClient{evalVal: int64(0)}
	locker := cacheredis.NewLocker(f)

	release, ok, err := locker.Acquire(t.Context(), "users:1", time.Minute)
	if err != nil {
		t.Fatalf("busy lock must not fail: %v", err)
	}
	if ok {
		t.Fatal("busy lock must report ok=false")
	}
	if release != nil {
		t.Fatal("busy lock must not return release")
	}
	calls := f.evalCalls()
	if len(calls) != 1 {
		t.Fatalf("busy acquire must make exactly one Eval, got %d", len(calls))
	}
}

func TestLockerAcquireError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{evalErr: boom}
	locker := cacheredis.NewLocker(f)

	release, ok, err := locker.Acquire(t.Context(), "users:1", time.Minute)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if ok || release != nil {
		t.Fatalf("failed acquire returned ok=%v, release non-nil=%v", ok, release != nil)
	}
	if !strings.Contains(err.Error(), cacheredis.DefaultLockPrefix+"users:1") {
		t.Fatalf("err must name the lock key: %v", err)
	}
}

func TestLockerTTL(t *testing.T) {
	tests := []struct {
		name string
		ttl  time.Duration
		want time.Duration
	}{
		{name: "zero means default", ttl: 0, want: cacheredis.DefaultLockTTL},
		{name: "negative means default", ttl: -time.Second, want: cacheredis.DefaultLockTTL},
		{name: "explicit ttl wins", ttl: 250 * time.Millisecond, want: 250 * time.Millisecond},
		{name: "long explicit ttl wins", ttl: 30 * time.Second, want: 30 * time.Second},
		{name: "sub-millisecond ttl is clamped", ttl: 500 * time.Microsecond, want: time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeClient{evalVal: int64(1)}
			locker := cacheredis.NewLocker(f)
			if _, ok, err := locker.Acquire(t.Context(), "k", tt.ttl); err != nil || !ok {
				t.Fatalf("acquire: %v %v", ok, err)
			}
			args := f.evalCalls()[0].args
			wantMS := tt.want.Milliseconds()
			if got, ok := args[1].(int64); !ok || got != wantMS {
				t.Fatalf("ttl = %v, want %d ms", args[1], wantMS)
			}
		})
	}
}

func TestLockerUniqueTokens(t *testing.T) {
	f := &fakeClient{evalVal: int64(1)}
	locker := cacheredis.NewLocker(f)

	release1, ok, err := locker.Acquire(t.Context(), "k", time.Minute)
	if err != nil || !ok {
		t.Fatalf("first acquire: %v %v", ok, err)
	}
	release2, ok, err := locker.Acquire(t.Context(), "k", time.Minute)
	if err != nil || !ok {
		t.Fatalf("second acquire: %v %v", ok, err)
	}
	release1()
	release2()

	calls := f.evalCalls()
	if len(calls) != 4 {
		t.Fatalf("eval calls = %d, want 4 (2 acquire + 2 release)", len(calls))
	}
	token1 := calls[0].args[0].(string)
	token2 := calls[1].args[0].(string)
	if token1 == token2 {
		t.Fatalf("lock tokens must be unique: %q", token1)
	}
	if calls[2].args[0] != token1 || calls[3].args[0] != token2 {
		t.Fatalf("releases must use their own tokens: %v %v", calls[2].args, calls[3].args)
	}
}

func TestLockerReleaseErrorIgnored(t *testing.T) {
	f := &fakeClient{
		evalFn: func(script string, _ []string, _ ...any) (any, error) {
			if isReleaseScript(script) {
				return nil, errors.New("release failed")
			}
			return int64(1), nil
		},
	}
	locker := cacheredis.NewLocker(f)

	release, ok, err := locker.Acquire(t.Context(), "k", time.Minute)
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	release() // ошибка Eval не должна паниковать: ключ истечёт по TTL

	if calls := f.evalCalls(); len(calls) != 2 {
		t.Fatalf("eval calls = %d, want 2", len(calls))
	}
}

// ─── интеграционные тесты Locker (FLECTA_TEST_REDIS_ADDR) ──────────────

func TestIntegrationLocker(t *testing.T) {
	_, client, _ := integrationCache(t)
	locker := cacheredis.NewLocker(client)
	ctx := t.Context()

	key := "lock:" + t.Name()
	t.Cleanup(func() {
		_ = client.Del(context.Background(), cacheredis.DefaultLockPrefix+key).Err()
	})

	release, ok, err := locker.Acquire(ctx, key, time.Minute)
	if err != nil || !ok {
		t.Fatalf("acquire = %v, %v; want true, nil", ok, err)
	}

	// Второй владелец не получает занятую блокировку.
	release2, ok2, err := locker.Acquire(ctx, key, time.Minute)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if ok2 || release2 != nil {
		t.Fatal("second acquire must fail while lock is held")
	}

	release()

	// После release блокировка снова доступна.
	release3, ok3, err := locker.Acquire(ctx, key, time.Minute)
	if err != nil || !ok3 {
		t.Fatalf("acquire after release = %v, %v", ok3, err)
	}
	release3()
}

func TestIntegrationLockerExpiryAndStaleRelease(t *testing.T) {
	_, client, _ := integrationCache(t)
	locker := cacheredis.NewLocker(client)
	ctx := t.Context()

	key := "stale:" + t.Name()
	t.Cleanup(func() {
		_ = client.Del(context.Background(), cacheredis.DefaultLockPrefix+key).Err()
	})

	// Короткая аренда истекла, ключ занял новый владелец.
	releaseA, ok, err := locker.Acquire(ctx, key, 100*time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("acquire A = %v, %v", ok, err)
	}
	time.Sleep(250 * time.Millisecond)

	releaseB, ok, err := locker.Acquire(ctx, key, time.Minute)
	if err != nil || !ok {
		t.Fatalf("acquire B after expiry = %v, %v", ok, err)
	}

	// Запоздалый release старого владельца не должен снять чужую блокировку.
	releaseA()
	releaseC, ok, err := locker.Acquire(ctx, key, time.Minute)
	if err != nil {
		t.Fatalf("acquire C: %v", err)
	}
	if ok {
		releaseC()
		t.Fatal("stale release removed the current owner's lock")
	}

	releaseB()
}
