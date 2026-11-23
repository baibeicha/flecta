package redis_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	rlredis "github.com/baibeicha/flecta/web/ratelimit/redis"
	"github.com/redis/go-redis/v9"
)

// addrEnv — переменная окружения с адресом тестового Redis. Если она не
// задана, интеграционные тесты пропускаются (t.Skip) и сеть не трогается.
const addrEnv = "FLECTA_TEST_REDIS_ADDR"

// integrationLimiter подключается к Redis из окружения (иначе пропускает тест)
// и отдаёт лимитер с уникальным префиксом теста, живой клиент и сам префикс.
// Cleanup сносит все ключи префикса, чтобы не мусорить в общем Redis.
func integrationLimiter(tb testing.TB, cfg *rlredis.Section) (*rlredis.Limiter, *redis.Client, string) {
	tb.Helper()
	addr := os.Getenv(addrEnv)
	if addr == "" {
		tb.Skipf("%s is not set: skipping Redis integration test", addrEnv)
	}
	client, err := rlredis.Connect(tb.Context(), &rlredis.Section{Addr: addr})
	if err != nil {
		tb.Fatalf("connect %s: %v", addr, err)
	}
	tb.Cleanup(func() { _ = client.Close() })

	prefix := "flecta:it:rl:" + tb.Name() + ":"
	section := *cfg
	section.Prefix = prefix
	l, err := rlredis.New(client, &section)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	tb.Cleanup(func() { cleanupPrefix(client, prefix) })
	return l, client, prefix
}

// cleanupPrefix удаляет все ключи теста (SCAN по префиксу).
func cleanupPrefix(client *redis.Client, prefix string) {
	ctx := context.Background()
	var keys []string
	iter := client.Scan(ctx, 0, prefix+"*", 100).Iterator()
	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
	}
	if iter.Err() != nil || len(keys) == 0 {
		return
	}
	_ = client.Del(ctx, keys...).Err()
}

func TestIntegrationAllow(t *testing.T) {
	l, client, prefix := integrationLimiter(t, &rlredis.Section{RPS: 5, Burst: 2})
	ctx := t.Context()
	const key = "ip:198.51.100.7"

	for i := 1; i <= 2; i++ {
		ok, retry, err := l.Allow(ctx, key)
		if err != nil {
			t.Fatalf("allow %d: %v", i, err)
		}
		if !ok || retry != 0 {
			t.Fatalf("allow %d = %v, %v; want true, 0", i, ok, retry)
		}
	}

	ok, retry, err := l.Allow(ctx, key)
	if err != nil {
		t.Fatalf("denied allow: %v", err)
	}
	if ok {
		t.Fatal("third allow = true, want false")
	}
	// 1/5 c = 200 мс, но не меньше миллисекунды и не больше секунды.
	if retry <= 0 || retry > time.Second {
		t.Fatalf("retryAfter = %v, want (0, 1s]", retry)
	}

	// Состояние лежит в одном хеше prefix+key: поля tokens и last.
	full := prefix + key
	state, err := client.HGetAll(ctx, full).Result()
	if err != nil {
		t.Fatalf("HGETALL %q: %v", full, err)
	}
	for _, field := range []string{"tokens", "last"} {
		if _, ok := state[field]; !ok {
			t.Fatalf("hash %q has no field %q: %v", full, field, state)
		}
	}
	if tokens, err := strconv.ParseFloat(state["tokens"], 64); err != nil || tokens > 1 {
		t.Fatalf("tokens = %q, want exhausted bucket", state["tokens"])
	}
	if ttl, err := client.TTL(ctx, full).Result(); err != nil || ttl <= 0 {
		t.Fatalf("TTL = %v, %v; want positive", ttl, err)
	}

	// После ожидания токен появляется.
	time.Sleep(retry + 100*time.Millisecond)
	if ok, _, err := l.Allow(ctx, key); err != nil || !ok {
		t.Fatalf("after retry: ok = %v, err = %v; want allow", ok, err)
	}
}

func TestIntegrationMiddleware(t *testing.T) {
	l, _, _ := integrationLimiter(t, &rlredis.Section{RPS: 1, Burst: 1})
	h := l.Middleware()(okHandler())
	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newRequest("203.0.113.77:1234", "/", nil))
		return rec
	}

	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", rec.Code)
	}
	rec := do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", rec.Code)
	}
	if got := retryAfterSeconds(t, rec); got != 1 {
		t.Fatalf("Retry-After = %d, want 1", got)
	}
	if !strings.Contains(rec.Body.String(), "rate limit exceeded") {
		t.Fatalf("body = %q, want rate limit error", rec.Body.String())
	}
}

func TestIntegrationEnable(t *testing.T) {
	addr := os.Getenv(addrEnv)
	if addr == "" {
		t.Skipf("%s is not set: skipping Redis integration test", addrEnv)
	}

	rlredis.Enable()

	prefix := "flecta:it:rl:" + t.Name() + ":"
	app := flecta.New(
		flecta.Set("flecta.ratelimit.redis.addr", addr),
		flecta.Set("flecta.ratelimit.redis.prefix", prefix),
		flecta.Set("flecta.ratelimit.redis.rps", 1.0),
		flecta.Set("flecta.ratelimit.redis.burst", 1),
	)
	if err := app.Build(t.Context()); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	l, err := app.Container().Resolve[*rlredis.Limiter]()
	if err != nil {
		t.Fatalf("resolve limiter: %v", err)
	}
	client, err := rlredis.Connect(t.Context(), &rlredis.Section{Addr: addr})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		cleanupPrefix(client, prefix)
	})

	ctx := t.Context()
	if ok, _, err := l.Allow(ctx, "ip:192.0.2.11"); err != nil || !ok {
		t.Fatalf("first allow: ok = %v, err = %v", ok, err)
	}
	if ok, _, err := l.Allow(ctx, "ip:192.0.2.11"); err != nil || ok {
		t.Fatalf("second allow: ok = %v, err = %v", ok, err)
	}
	if n, err := client.Exists(ctx, prefix+"ip:192.0.2.11").Result(); err != nil || n != 1 {
		t.Fatalf("bucket exists = %d, %v; want 1", n, err)
	}
}
