package redis_test

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web"
	rlredis "github.com/baibeicha/flecta/web/ratelimit/redis"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
)

var _ redis.UniversalClient = (*fakeClient)(nil)

// fakeBucket — состояние одного бакета в эмуляции Lua-скрипта.
type fakeBucket struct {
	tokens float64
	last   int64
}

// evalCall — запомненные аргументы Eval.
type evalCall struct {
	script string
	keys   []string
	args   []any
}

// fakeClient — UniversalClient без Redis: Eval и EvalSha эмулируют
// Lua-скрипт в Go, остальные методы не вызываются (встроенный интерфейс
// даёт их сигнатуры).
//
// loaded хранит SHA1 уже выполненных скриптов, как кэш скриптов Redis:
// первый EVALSHA получает NOSCRIPT, после чего redis.Script.Run уходит в
// EVAL, а второй EVALSHA выполняется уже напрямую.
type fakeClient struct {
	redis.UniversalClient

	mu      sync.Mutex
	buckets map[string]*fakeBucket
	ttls    map[string]int64
	loaded  map[string]struct{}
	evals   []evalCall
	shas    []string
	err     error

	// reply подменяет ответ скрипта (проверка обработки неожиданных ответов).
	reply    any
	replySet bool
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		buckets: make(map[string]*fakeBucket),
		ttls:    make(map[string]int64),
		loaded:  make(map[string]struct{}),
	}
}

func (f *fakeClient) Eval(_ context.Context, script string, keys []string, args ...any) *redis.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evals = append(f.evals, evalCall{
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]any(nil), args...),
	})
	sum := sha1.Sum([]byte(script))
	f.loaded[hex.EncodeToString(sum[:])] = struct{}{}
	return f.evalLocked(keys, args)
}

func (f *fakeClient) EvalSha(_ context.Context, sha string, keys []string, args ...any) *redis.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shas = append(f.shas, sha)
	if _, ok := f.loaded[sha]; !ok {
		return redis.NewCmdResult(nil, redis.ErrNoScript)
	}
	return f.evalLocked(keys, args)
}

// evalLocked повторяет алгоритм bucketLua: ленивое пополнение, списание
// токена или отказ с задержкой в миллисекундах.
func (f *fakeClient) evalLocked(keys []string, args []any) *redis.Cmd {
	if f.err != nil {
		return redis.NewCmdResult(nil, f.err)
	}
	if f.replySet {
		return redis.NewCmdResult(f.reply, nil)
	}
	if len(keys) != 1 {
		return redis.NewCmdResult(nil, fmt.Errorf("fake redis: want 1 key, got %d", len(keys)))
	}
	if len(args) != 4 {
		return redis.NewCmdResult(nil, fmt.Errorf("fake redis: want 4 args, got %d", len(args)))
	}
	now, err := fakeInt(args[0])
	if err != nil {
		return redis.NewCmdResult(nil, err)
	}
	rps, err := fakeFloat(args[1])
	if err != nil {
		return redis.NewCmdResult(nil, err)
	}
	burst, err := fakeFloat(args[2])
	if err != nil {
		return redis.NewCmdResult(nil, err)
	}
	ttl, err := fakeInt(args[3])
	if err != nil {
		return redis.NewCmdResult(nil, err)
	}

	b := f.buckets[keys[0]]
	if b == nil {
		b = &fakeBucket{tokens: burst, last: now}
		f.buckets[keys[0]] = b
	}
	if now > b.last {
		b.tokens = math.Min(burst, b.tokens+float64(now-b.last)*rps/1000)
	}
	b.last = now

	var allowed, retry int64
	if b.tokens >= 1 {
		b.tokens--
		allowed = 1
	} else {
		retry = int64(math.Ceil((1 - b.tokens) * 1000 / rps))
	}
	f.ttls[keys[0]] = ttl
	return redis.NewCmdResult([]any{allowed, retry}, nil)
}

func fakeInt(v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		return int64(n), nil
	default:
		return 0, fmt.Errorf("fake redis: unexpected integer %T", v)
	}
}

func fakeFloat(v any) (float64, error) {
	switch n := v.(type) {
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case float64:
		return n, nil
	default:
		return 0, fmt.Errorf("fake redis: unexpected number %T", v)
	}
}

func (f *fakeClient) evalCalls() []evalCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]evalCall(nil), f.evals...)
}

func (f *fakeClient) evalShaCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.shas...)
}

func (f *fakeClient) bucketKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.buckets))
	for key := range f.buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (f *fakeClient) ttlFor(key string) (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ttl, ok := f.ttls[key]
	return ttl, ok
}

// testClock — управляемые часы для NewWithClock.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// testPrincipal реализует web.Principal и interface{ Subject() string }.
type testPrincipal struct {
	subject     string
	authorities []string
}

func (p testPrincipal) Subject() string       { return p.subject }
func (p testPrincipal) Authorities() []string { return p.authorities }

// plainPrincipal реализует только web.Principal: для него нужен fallback на IP.
type plainPrincipal struct{}

func (plainPrincipal) Authorities() []string { return nil }

func newRequest(remoteAddr, path string, principal web.Principal) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = remoteAddr
	if principal != nil {
		r = r.WithContext(web.WithPrincipal(r.Context(), principal))
	}
	return r
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

func serve(l *rlredis.Limiter, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	l.Middleware()(okHandler()).ServeHTTP(rec, r)
	return rec
}

func mustLimiter(t *testing.T, f *fakeClient, cfg *rlredis.Section, clk *testClock) *rlredis.Limiter {
	t.Helper()
	if clk == nil {
		clk = newTestClock()
	}
	l, err := rlredis.NewWithClock(f, cfg, clk.Now)
	if err != nil {
		t.Fatalf("NewWithClock() error = %v", err)
	}
	if l == nil {
		t.Fatal("NewWithClock() = nil, want limiter")
	}
	return l
}

func retryAfterSeconds(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()
	raw := rec.Header().Get("Retry-After")
	if raw == "" {
		t.Fatal("Retry-After header is missing")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		t.Fatalf("Retry-After = %q, want integer seconds: %v", raw, err)
	}
	if n < 1 {
		t.Fatalf("Retry-After = %d, want >= 1", n)
	}
	return n
}

// ─── Allow: алгоритм ─────────────────────────────────────────────────────

func TestAllowTokenBucket(t *testing.T) {
	f := newFakeClient()
	clk := newTestClock()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 2, Burst: 2}, clk)
	ctx := t.Context()
	const key = "ip:198.51.100.1"

	// Burst пропускает ровно Burst запросов, retryAfter при allow равен нулю.
	for i := 1; i <= 2; i++ {
		ok, retry, err := l.Allow(ctx, key)
		if err != nil {
			t.Fatalf("allow %d: %v", i, err)
		}
		if !ok {
			t.Fatalf("allow %d = false, want true", i)
		}
		if retry != 0 {
			t.Fatalf("allow %d retryAfter = %v, want 0", i, retry)
		}
	}

	// Бакет пуст: до следующего токена 1/2 с.
	ok, retry, err := l.Allow(ctx, key)
	if err != nil {
		t.Fatalf("denied allow: %v", err)
	}
	if ok {
		t.Fatal("third allow = true, want false")
	}
	if retry != 500*time.Millisecond {
		t.Fatalf("retryAfter = %v, want 500ms", retry)
	}

	// Ключ бакета — prefix+key.
	if keys := f.bucketKeys(); len(keys) != 1 || keys[0] != "flecta:rl:ip:198.51.100.1" {
		t.Fatalf("bucket keys = %v, want [flecta:rl:ip:198.51.100.1]", keys)
	}
	if ttl, ok := f.ttlFor("flecta:rl:ip:198.51.100.1"); !ok || ttl < int64((10*time.Minute)/time.Millisecond) {
		t.Fatalf("bucket ttl = %d, %v; want >= 10m", ttl, ok)
	}

	// За 200 мс накапливается 0,4 токена: ждать (1-0,4)/2 = 300 мс.
	clk.Advance(200 * time.Millisecond)
	ok, retry, err = l.Allow(ctx, key)
	if err != nil || ok {
		t.Fatalf("after 200ms: ok = %v, err = %v; want denial", ok, err)
	}
	if retry < 300*time.Millisecond || retry > 302*time.Millisecond {
		t.Fatalf("retryAfter after 200ms = %v, want ~300ms", retry)
	}

	// Ещё 310 мс — токен появился.
	clk.Advance(310 * time.Millisecond)
	if ok, _, err := l.Allow(ctx, key); err != nil || !ok {
		t.Fatalf("after refill: ok = %v, err = %v; want allow", ok, err)
	}

	// Долгий простой не поднимает ёмкость выше burst.
	clk.Advance(10 * time.Second)
	allowed := 0
	for i := 0; i < 5; i++ {
		if ok, _, err := l.Allow(ctx, key); err != nil {
			t.Fatalf("loop allow: %v", err)
		} else if ok {
			allowed++
		}
	}
	if allowed != 2 {
		t.Fatalf("allowed after long idle = %d, want Burst (2)", allowed)
	}
}

func TestAllowKeysIndependent(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)
	ctx := t.Context()

	if ok, _, err := l.Allow(ctx, "ip:192.0.2.1"); err != nil || !ok {
		t.Fatalf("first key: %v %v", ok, err)
	}
	if ok, _, err := l.Allow(ctx, "ip:192.0.2.1"); err != nil || ok {
		t.Fatalf("first key second call: %v %v", ok, err)
	}
	if ok, _, err := l.Allow(ctx, "subject:alice"); err != nil || !ok {
		t.Fatalf("second key: %v %v", ok, err)
	}
	if ok, _, err := l.Allow(ctx, "subject:alice"); err != nil || ok {
		t.Fatalf("second key second call: %v %v", ok, err)
	}

	keys := f.bucketKeys()
	want := []string{"flecta:rl:ip:192.0.2.1", "flecta:rl:subject:alice"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("bucket keys = %v, want %v", keys, want)
	}
}

func TestAllowCustomPrefix(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, Prefix: "app:rl:"}, nil)

	if ok, _, err := l.Allow(t.Context(), "user:42"); err != nil || !ok {
		t.Fatalf("allow: %v %v", ok, err)
	}
	if keys := f.bucketKeys(); len(keys) != 1 || keys[0] != "app:rl:user:42" {
		t.Fatalf("bucket keys = %v, want [app:rl:user:42]", keys)
	}
}

func TestAllowEmptyKey(t *testing.T) {
	l := mustLimiter(t, newFakeClient(), &rlredis.Section{RPS: 1, Burst: 1}, nil)
	ok, retry, err := l.Allow(t.Context(), "")
	if err == nil {
		t.Fatal("Allow(empty key) error = nil, want error")
	}
	if ok {
		t.Fatal("Allow(empty key) = true, want false")
	}
	if retry != 0 {
		t.Fatalf("retryAfter = %v, want 0", retry)
	}
}

func TestAllowRedisError(t *testing.T) {
	f := newFakeClient()
	f.err = errors.New("boom")
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)

	ok, retry, err := l.Allow(t.Context(), "ip:192.0.2.9")
	if err == nil {
		t.Fatal("Allow error = nil, want redis error")
	}
	if !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "allow") {
		t.Fatalf("error = %v, want wrapped redis error", err)
	}
	if ok || retry != 0 {
		t.Fatalf("ok = %v, retryAfter = %v; want false, 0", ok, retry)
	}
}

func TestAllowNilLimiter(t *testing.T) {
	var l *rlredis.Limiter
	ok, retry, err := l.Allow(t.Context(), "ip:192.0.2.1")
	if err != nil || !ok || retry != 0 {
		t.Fatalf("nil limiter = %v, %v, %v; want true, 0, nil", ok, retry, err)
	}
}

func TestAllowMalformedReply(t *testing.T) {
	// Ответ не той формы должен вернуть ошибку, а не панику.
	f := newFakeClient()
	f.reply, f.replySet = []any{int64(1)}, true
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)
	if _, _, err := l.Allow(t.Context(), "ip:192.0.2.1"); err == nil {
		t.Fatal("malformed reply must be an error")
	} else if !strings.Contains(err.Error(), "reply") {
		t.Fatalf("error = %v, want reply error", err)
	}
}

// ─── Eval/EvalSha ────────────────────────────────────────────────────────

func TestEvalShaFallbackAndCache(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 2}, nil)
	ctx := t.Context()

	// Первый вызов: EVALSHA → NOSCRIPT → EVAL.
	if ok, _, err := l.Allow(ctx, "ip:192.0.2.1"); err != nil || !ok {
		t.Fatalf("first allow: %v %v", ok, err)
	}
	if got := len(f.evalShaCalls()); got != 1 {
		t.Fatalf("EVALSHA calls after first allow = %d, want 1", got)
	}
	evals := f.evalCalls()
	if len(evals) != 1 {
		t.Fatalf("EVAL calls after first allow = %d, want 1 (fallback)", len(evals))
	}
	script := evals[0].script
	for _, fragment := range []string{"HMGET", "tokens", "last", "HSET", "PEXPIRE"} {
		if !strings.Contains(script, fragment) {
			t.Fatalf("eval script does not contain %q:\n%s", fragment, script)
		}
	}
	if args := evals[0].args; len(args) != 4 {
		t.Fatalf("eval args = %v, want 4", args)
	}

	// Второй вызов: скрипт уже в кэше, EVAL больше не нужен.
	if ok, _, err := l.Allow(ctx, "ip:192.0.2.1"); err != nil || !ok {
		t.Fatalf("second allow: %v %v", ok, err)
	}
	if got := len(f.evalCalls()); got != 1 {
		t.Fatalf("EVAL calls after second allow = %d, want 1", got)
	}
	if got := len(f.evalShaCalls()); got != 2 {
		t.Fatalf("EVALSHA calls after second allow = %d, want 2", got)
	}
}

// ─── Middleware ──────────────────────────────────────────────────────────

func TestMiddleware429(t *testing.T) {
	f := newFakeClient()
	clk := newTestClock()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 2, Burst: 1}, clk)

	var nextCalls int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusOK)
	})
	h := l.Middleware()(next)
	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newRequest("203.0.113.5:4321", "/", nil))
		return rec
	}

	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", rec.Code)
	}
	rec := do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", rec.Code)
	}
	if nextCalls != 1 {
		t.Fatalf("next calls = %d, want 1", nextCalls)
	}
	if got := retryAfterSeconds(t, rec); got != 1 {
		t.Fatalf("Retry-After = %d, want 1", got)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	if body["error"] != "rate limit exceeded" {
		t.Fatalf("error = %q, want %q", body["error"], "rate limit exceeded")
	}

	// Через 0,5 с накапливается токен и запрос снова проходит.
	clk.Advance(500 * time.Millisecond)
	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("after refill status = %d, want 200", rec.Code)
	}
}

func TestMiddlewareRetryAfterWholeSeconds(t *testing.T) {
	f := newFakeClient()
	clk := newTestClock()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 0.5, Burst: 1}, clk)
	h := l.Middleware()(okHandler())
	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newRequest("192.0.2.55:1234", "/", nil))
		return rec
	}

	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", rec.Code)
	}
	rec := do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", rec.Code)
	}
	if got := retryAfterSeconds(t, rec); got != 2 {
		t.Fatalf("Retry-After = %d, want 2", got)
	}

	// За секунду накоплено 0,5 токена: до следующего ровно 1 секунда.
	clk.Advance(time.Second)
	rec = do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after 1s status = %d, want 429", rec.Code)
	}
	if got := retryAfterSeconds(t, rec); got != 1 {
		t.Fatalf("Retry-After after 1s = %d, want 1", got)
	}

	clk.Advance(time.Second)
	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("after 2s status = %d, want 200", rec.Code)
	}
}

func TestMiddlewareKeyBySubject(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, KeyBy: "subject"}, nil)
	const addr = "203.0.113.20:5555"

	alice := testPrincipal{subject: "alice"}
	if rec := serve(l, newRequest(addr, "/", alice)); rec.Code != http.StatusOK {
		t.Fatalf("alice first: status = %d, want 200", rec.Code)
	}
	// Subject общий для разных IP.
	if rec := serve(l, newRequest("203.0.113.99:1111", "/", alice)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("alice from other IP: status = %d, want 429", rec.Code)
	}

	bob := testPrincipal{subject: "bob"}
	if rec := serve(l, newRequest(addr, "/", bob)); rec.Code != http.StatusOK {
		t.Fatalf("bob: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest(addr, "/", bob)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("bob second: status = %d, want 429", rec.Code)
	}

	// Principal без Subject() — fallback на IP.
	plain := plainPrincipal{}
	if rec := serve(l, newRequest(addr, "/", plain)); rec.Code != http.StatusOK {
		t.Fatalf("plain principal first: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("anonymous after plain principal: status = %d, want 429", rec.Code)
	}
	// Пустой subject тоже уходит в IP-бакет.
	if rec := serve(l, newRequest(addr, "/", testPrincipal{subject: "   "})); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blank subject: status = %d, want 429", rec.Code)
	}

	keys := f.bucketKeys()
	want := []string{
		"flecta:rl:ip:203.0.113.20",
		"flecta:rl:subject:alice",
		"flecta:rl:subject:bob",
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("bucket keys = %v, want %v", keys, want)
	}
}

func TestMiddlewareKeyByIP(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)

	// Порт не входит в ключ.
	if rec := serve(l, newRequest("198.51.100.10:1111", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("first: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest("198.51.100.10:9999", "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same host other port: status = %d, want 429", rec.Code)
	}
	if keys := f.bucketKeys(); len(keys) != 1 || keys[0] != "flecta:rl:ip:198.51.100.10" {
		t.Fatalf("bucket keys = %v", keys)
	}

	// Пустой RemoteAddr не смешивается с реальным IP.
	l2 := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, Prefix: "unknown:"}, nil)
	if rec := serve(l2, newRequest("", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("empty RemoteAddr: status = %d, want 200", rec.Code)
	}
	if rec := serve(l2, newRequest("", "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second empty RemoteAddr: status = %d, want 429", rec.Code)
	}
	if rec := serve(l2, newRequest("192.0.2.42:1234", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("real IP: status = %d, want 200", rec.Code)
	}
}

func TestMiddlewareTrustedProxies(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)
	mw, err := web.TrustedProxies([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatalf("TrustedProxies: %v", err)
	}
	h := mw(l.Middleware()(okHandler()))
	do := func(addr, xff string) *httptest.ResponseRecorder {
		r := newRequest(addr, "/", nil)
		r.Header.Set("X-Forwarded-For", xff)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// За доверенным прокси разные клиенты независимы, повтор упирается в лимит.
	if rec := do("10.1.1.1:1111", "198.51.100.1"); rec.Code != http.StatusOK {
		t.Fatalf("client A: status = %d, want 200", rec.Code)
	}
	if rec := do("10.1.1.1:1111", "198.51.100.2"); rec.Code != http.StatusOK {
		t.Fatalf("client B: status = %d, want 200", rec.Code)
	}
	if rec := do("10.2.2.2:1111", "198.51.100.1"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client A again: status = %d, want 429", rec.Code)
	}
}

func TestMiddlewareSkipPaths(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{
		RPS:       1,
		Burst:     1,
		SkipPaths: []string{"/health", " /metrics ", ""},
	}, nil)

	for _, path := range []string{"/health", "/health?verbose=1", "/metrics"} {
		if rec := serve(l, newRequest("192.0.2.7:1234", path, nil)); rec.Code != http.StatusOK {
			t.Fatalf("skip path %q: status = %d, want 200", path, rec.Code)
		}
	}
	if got := len(f.evalCalls()) + len(f.evalShaCalls()); got != 0 {
		t.Fatalf("skipped paths touched Redis: %d eval calls", got)
	}

	// Первый не-skip запрос расходует единственный токен.
	if rec := serve(l, newRequest("192.0.2.7:1234", "/api", nil)); rec.Code != http.StatusOK {
		t.Fatalf("/api: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest("192.0.2.7:1234", "/api", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second /api: status = %d, want 429", rec.Code)
	}
	// Совпадение по SkipPaths точное, а не по префиксу.
	if rec := serve(l, newRequest("192.0.2.7:1234", "/healthz", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("/healthz: status = %d, want 429", rec.Code)
	}
}

func TestMiddlewareFailOpen(t *testing.T) {
	f := newFakeClient()
	f.err = errors.New("connection refused")
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1}, nil)

	var nextCalls int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	l.Middleware()(next).ServeHTTP(rec, newRequest("192.0.2.77:1234", "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (fail-open)", rec.Code)
	}
	if nextCalls != 1 {
		t.Fatalf("next calls = %d, want 1", nextCalls)
	}
	if h := rec.Header().Get("Retry-After"); h != "" {
		t.Fatalf("Retry-After = %q on fail-open, want empty", h)
	}
}

func TestMiddlewareNilLimiter(t *testing.T) {
	var l *rlredis.Limiter
	var nextCalls int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	l.Middleware()(next).ServeHTTP(rec, newRequest("192.0.2.1:1234", "/", nil))
	if rec.Code != http.StatusOK || nextCalls != 1 {
		t.Fatalf("nil limiter: status = %d, next calls = %d", rec.Code, nextCalls)
	}
}

func TestMiddlewarePriority(t *testing.T) {
	l := mustLimiter(t, newFakeClient(), &rlredis.Section{RPS: 1, Burst: 1}, nil)
	if got := l.MiddlewarePriority(); got != 20 {
		t.Fatalf("MiddlewarePriority() = %d, want 20", got)
	}
}

func TestMiddlewareConcurrentBurst(t *testing.T) {
	f := newFakeClient()
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 10}, nil)

	var allowed atomic.Int64
	var denied atomic.Int64
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		allowed.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	h := l.Middleware()(next)

	const n = 100
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, newRequest("192.0.2.44:1234", "/", nil))
			if rec.Code == http.StatusTooManyRequests {
				denied.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := allowed.Load(); got != 10 {
		t.Fatalf("allowed = %d, want exactly Burst (10)", got)
	}
	if got := denied.Load(); got != n-10 {
		t.Fatalf("denied = %d, want %d", got, n-10)
	}
}

// ─── New/секция/Connect ──────────────────────────────────────────────────

func TestDefaults(t *testing.T) {
	f := newFakeClient()
	l, err := rlredis.New(f, nil)
	if err != nil {
		t.Fatalf("New(nil) error = %v", err)
	}
	if l == nil {
		t.Fatal("New(nil) = nil, want limiter")
	}

	// По умолчанию burst = 20, rps = 10.
	for i := 1; i <= 20; i++ {
		if ok, _, err := l.Allow(t.Context(), "ip:192.0.2.30"); err != nil || !ok {
			t.Fatalf("default burst, request %d: ok = %v, err = %v", i, ok, err)
		}
	}
	if ok, _, err := l.Allow(t.Context(), "ip:192.0.2.30"); err != nil || ok {
		t.Fatalf("default burst exceeded: ok = %v, err = %v", ok, err)
	}

	// Пустая секция даёт те же значения и префикс по умолчанию.
	l2, err := rlredis.New(f, &rlredis.Section{})
	if err != nil {
		t.Fatalf("New(empty section) error = %v", err)
	}
	if ok, _, err := l2.Allow(t.Context(), "ip:192.0.2.31"); err != nil || !ok {
		t.Fatalf("empty section: ok = %v, err = %v", ok, err)
	}
	keys := f.bucketKeys()
	found := false
	for _, key := range keys {
		if key == "flecta:rl:ip:192.0.2.31" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bucket keys = %v, want default prefix", keys)
	}
}

func TestNewErrors(t *testing.T) {
	f := newFakeClient()
	tests := []struct {
		name   string
		client redis.UniversalClient
		cfg    *rlredis.Section
	}{
		{name: "nil client", client: nil, cfg: &rlredis.Section{RPS: 1, Burst: 1}},
		{name: "negative rps", client: f, cfg: &rlredis.Section{RPS: -1, Burst: 1}},
		{name: "nan rps", client: f, cfg: &rlredis.Section{RPS: math.NaN(), Burst: 1}},
		{name: "inf rps", client: f, cfg: &rlredis.Section{RPS: math.Inf(1), Burst: 1}},
		{name: "negative burst", client: f, cfg: &rlredis.Section{RPS: 1, Burst: -1}},
		{name: "unknown key_by", client: f, cfg: &rlredis.Section{RPS: 1, Burst: 1, KeyBy: "header"}},
		{name: "uppercase key_by", client: f, cfg: &rlredis.Section{RPS: 1, Burst: 1, KeyBy: "IP"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l, err := rlredis.New(tc.client, tc.cfg)
			if err == nil {
				t.Fatalf("New(%+v) = %v, want error", tc.cfg, l)
			}
			if l != nil {
				t.Fatalf("New(%+v) limiter = %v, want nil on error", tc.cfg, l)
			}
		})
	}
}

func TestNewWithClockNil(t *testing.T) {
	l, err := rlredis.NewWithClock(newFakeClient(), &rlredis.Section{RPS: 1, Burst: 1}, nil)
	if err != nil {
		t.Fatalf("NewWithClock(..., nil) error = %v", err)
	}
	if ok, _, err := l.Allow(t.Context(), "ip:192.0.2.60"); err != nil || !ok {
		t.Fatalf("first: ok = %v, err = %v", ok, err)
	}
	if ok, _, err := l.Allow(t.Context(), "ip:192.0.2.60"); err != nil || ok {
		t.Fatalf("second: ok = %v, err = %v", ok, err)
	}
}

func TestSectionDefaults(t *testing.T) {
	// Теги default применяет config.Loader: секция целиком может отсутствовать
	// в конфиге, но New/Connect получат заполненные поля.
	loader := config.New(config.Set("flecta.ratelimit.redis.rps", 5.0))
	if err := loader.Register(config.Section{
		Path: "flecta.ratelimit.redis",
		Type: reflect.TypeFor[rlredis.Section](),
	}); err != nil {
		t.Fatalf("register section: %v", err)
	}
	if err := loader.Load(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}

	v, ok := loader.Value(reflect.TypeFor[rlredis.Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	cfg, ok := v.(*rlredis.Section)
	if !ok {
		t.Fatalf("section value is %T, want *rlredis.Section", v)
	}
	if cfg.Addr != rlredis.DefaultAddr {
		t.Errorf("addr = %q, want %q", cfg.Addr, rlredis.DefaultAddr)
	}
	if cfg.DB != 0 {
		t.Errorf("db = %d, want 0", cfg.DB)
	}
	if cfg.Prefix != rlredis.DefaultPrefix {
		t.Errorf("prefix = %q, want %q", cfg.Prefix, rlredis.DefaultPrefix)
	}
	if cfg.RPS != 5 {
		t.Errorf("rps = %v, want override 5", cfg.RPS)
	}
	if cfg.Burst != rlredis.DefaultBurst {
		t.Errorf("burst = %d, want %d", cfg.Burst, rlredis.DefaultBurst)
	}
	if cfg.KeyBy != rlredis.DefaultKeyBy {
		t.Errorf("key_by = %q, want %q", cfg.KeyBy, rlredis.DefaultKeyBy)
	}
	if len(cfg.SkipPaths) != 0 {
		t.Errorf("skip_paths = %v, want empty", cfg.SkipPaths)
	}
	if !cfg.Password.IsZero() {
		t.Errorf("password = %v, want empty", cfg.Password)
	}
}

func TestConnectNilConfig(t *testing.T) {
	client, err := rlredis.Connect(t.Context(), nil)
	if err == nil {
		_ = client.Close()
		t.Fatal("Connect(nil) error = nil, want error")
	}
	if client != nil {
		t.Fatalf("Connect(nil) client = %v, want nil", client)
	}
}

func TestConnectPingError(t *testing.T) {
	// go-redis повторяет dial и пишет об этом в stderr — для теста это шум.
	logging.Disable()
	t.Cleanup(logging.Enable)

	client, err := rlredis.Connect(t.Context(), &rlredis.Section{Addr: "127.0.0.1:1"})
	if err == nil {
		_ = client.Close()
		t.Fatal("unreachable Redis must fail")
	}
	if !strings.Contains(err.Error(), "ping 127.0.0.1:1") {
		t.Fatalf("want ping error, got %v", err)
	}
}

// ─── Enable ──────────────────────────────────────────────────────────────

func TestEnableIdempotent(t *testing.T) {
	// Повторные вызовы не должны паниковать или регистрировать секцию дважды.
	rlredis.Enable()
	rlredis.Enable()
	rlredis.Enable()
}

func TestEnableRegistersComponent(t *testing.T) {
	logging.Disable()
	t.Cleanup(logging.Enable)

	rlredis.Enable()

	// Адрес заведомо закрыт: сборка должна упасть на Ping, а не на резолве
	// секции или конструктора, — так проверяется вся регистрация из Enable.
	app := flecta.New(flecta.Set("flecta.ratelimit.redis.addr", "127.0.0.1:1"))
	err := app.Build(t.Context())
	if err == nil {
		t.Fatal("unreachable Redis must fail the build")
	}
	if !strings.Contains(err.Error(), "ratelimit/redis: ping") {
		t.Fatalf("want ratelimit/redis ping error, got %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestMiddlewareFailClosed(t *testing.T) {
	f := newFakeClient()
	f.err = errors.New("connection refused")
	l := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, FailClosed: true}, nil)

	var nextCalls int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	l.Middleware()(next).ServeHTTP(rec, newRequest("192.0.2.78:1234", "/", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (fail-closed)", rec.Code)
	}
	if nextCalls != 0 {
		t.Fatalf("next calls = %d, want 0", nextCalls)
	}
	if h := rec.Header().Get("Retry-After"); h != "1" {
		t.Fatalf("Retry-After = %q, want 1", h)
	}
}

type structPrincipal struct {
	Subject string
}

func (*structPrincipal) Authorities() []string { return nil }

func TestMiddlewareAfterAuthAndStructSubjectFallback(t *testing.T) {
	f := newFakeClient()
	ipLim := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, KeyBy: "ip"}, nil)
	if ipLim.MiddlewareAfterAuth() {
		t.Fatal("ip limiter MiddlewareAfterAuth() = true, want false")
	}
	var nilLim *rlredis.Limiter
	if nilLim.MiddlewareAfterAuth() {
		t.Fatal("nil limiter MiddlewareAfterAuth() = true, want false")
	}

	subjLim := mustLimiter(t, f, &rlredis.Section{RPS: 1, Burst: 1, KeyBy: "subject"}, nil)
	if !subjLim.MiddlewareAfterAuth() {
		t.Fatal("subject limiter MiddlewareAfterAuth() = false, want true")
	}

	ctx := web.WithPrincipal(context.Background(), &structPrincipal{Subject: "user-42"})
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	req.RemoteAddr = "192.0.2.99:1234"

	rec := httptest.NewRecorder()
	subjLim.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.evals) == 0 || len(f.evals[0].keys) != 1 || f.evals[0].keys[0] != "flecta:rl:subject:user-42" {
		t.Fatalf("unexpected bucket key: %+v", f.evals)
	}
}

type getSubjectPrincipal struct {
	id string
}

func (p getSubjectPrincipal) Authorities() []string { return nil }
func (p getSubjectPrincipal) GetSubject() string    { return p.id }

func TestMiddlewareKeyByGetSubjectAndNilTypedPrincipal(t *testing.T) {
	f := newFakeClient()
	lim := mustLimiter(t, f, &rlredis.Section{RPS: 10, Burst: 10, KeyBy: "subject"}, nil)

	// GetSubject() fast path.
	ctx := web.WithPrincipal(context.Background(), getSubjectPrincipal{id: "user-99"})
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	req.RemoteAddr = "192.0.2.50:1234"
	rec := httptest.NewRecorder()
	lim.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	// Nil typed pointer principal falls back to IP without panicking.
	var nilSP *structPrincipal
	ctxNil := web.WithPrincipal(context.Background(), nilSP)
	reqNil := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctxNil)
	reqNil.RemoteAddr = "192.0.2.51:1234"
	recNil := httptest.NewRecorder()
	lim.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recNil.Code)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.buckets["flecta:rl:subject:user-99"]; !ok {
		t.Fatalf("missing bucket flecta:rl:subject:user-99 in %+v", f.buckets)
	}
	if _, ok := f.buckets["flecta:rl:ip:192.0.2.51"]; !ok {
		t.Fatalf("missing bucket flecta:rl:ip:192.0.2.51 in %+v", f.buckets)
	}
}
