package ratelimit_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/ratelimit"
)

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
type plainPrincipal struct {
	authorities []string
}

func (p plainPrincipal) Authorities() []string { return p.authorities }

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

func serve(l *ratelimit.Limiter, r *http.Request) *httptest.ResponseRecorder {
	return serveWith(l, okHandler(), r)
}

func serveWith(l *ratelimit.Limiter, next http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	l.Middleware()(next).ServeHTTP(rec, r)
	return rec
}

func mustLimiter(t *testing.T, cfg *ratelimit.Section, clk *testClock) *ratelimit.Limiter {
	t.Helper()
	l, err := ratelimit.NewWithClock(cfg, clk.Now)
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

func TestBurstRefillAndRetryAfter(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 2, Burst: 3}, clk)

	var nextCalls atomic.Int64
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	h := l.Middleware()(next)
	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newRequest("203.0.113.5:4321", "/", nil))
		return rec
	}

	// Burst пропускает ровно Burst запросов.
	for i := 1; i <= 3; i++ {
		if rec := do(); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i, rec.Code)
		}
	}
	if got := nextCalls.Load(); got != 3 {
		t.Fatalf("next handler calls = %d, want 3", got)
	}

	// Следующий запрос — 429 с Retry-After и JSON-телом.
	rec := do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if got := nextCalls.Load(); got != 3 {
		t.Fatalf("next handler calls after 429 = %d, want 3", got)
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

	// 0,5 с при 2 rps — ровно один токен.
	clk.Advance(500 * time.Millisecond)
	if rec := do(); rec.Code != http.StatusOK {
		t.Fatalf("after refill: status = %d, want 200", rec.Code)
	}
	if got := nextCalls.Load(); got != 4 {
		t.Fatalf("next handler calls = %d, want 4", got)
	}

	// Токен израсходован — снова 429.
	if rec := do(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after spending refilled token: status = %d, want 429", rec.Code)
	}

	// Долгий простой не увеличивает ёмкость сверх Burst.
	clk.Advance(10 * time.Second)
	for i := 1; i <= 3; i++ {
		if rec := do(); rec.Code != http.StatusOK {
			t.Fatalf("after long idle, request %d: status = %d, want 200", i, rec.Code)
		}
	}
	if rec := do(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after burst refill: status = %d, want 429", rec.Code)
	}
}

func TestDifferentIPsIndependent(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk)

	if rec := serve(l, newRequest("198.51.100.10:1111", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("first IP: status = %d, want 200", rec.Code)
	}
	// Другой порт того же host — тот же ключ.
	if rec := serve(l, newRequest("198.51.100.10:9999", "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same host, other port: status = %d, want 429", rec.Code)
	}
	// Другой IP имеет собственный бакет.
	if rec := serve(l, newRequest("198.51.100.11:1111", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("second IP: status = %d, want 200", rec.Code)
	}
}

func TestUnknownRemoteAddr(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk)

	if rec := serve(l, newRequest("", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("empty RemoteAddr: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest("", "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second empty RemoteAddr: status = %d, want 429", rec.Code)
	}
	// Пустой адрес не должен смешиваться с реальным IP.
	if rec := serve(l, newRequest("192.0.2.42:1234", "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("real IP: status = %d, want 200", rec.Code)
	}
}

func TestSkipPaths(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{
		RPS:       1,
		Burst:     1,
		SkipPaths: []string{"/health", " /metrics ", ""},
	}, clk)

	for _, path := range []string{"/health", "/health?verbose=1", "/metrics"} {
		if rec := serve(l, newRequest("192.0.2.7:1234", path, nil)); rec.Code != http.StatusOK {
			t.Fatalf("skip path %q: status = %d, want 200", path, rec.Code)
		}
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

func TestKeyBySubject(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1, KeyBy: "subject"}, clk)
	const addr = "203.0.113.20:5555"

	alice := testPrincipal{subject: "alice", authorities: []string{"role:user"}}
	if rec := serve(l, newRequest(addr, "/", alice)); rec.Code != http.StatusOK {
		t.Fatalf("alice first: status = %d, want 200", rec.Code)
	}
	// Subject общий для разных IP.
	if rec := serve(l, newRequest("203.0.113.99:1111", "/", alice)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("alice second from other IP: status = %d, want 429", rec.Code)
	}

	bob := testPrincipal{subject: "bob", authorities: []string{"role:user"}}
	if rec := serve(l, newRequest(addr, "/", bob)); rec.Code != http.StatusOK {
		t.Fatalf("bob: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest(addr, "/", bob)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("bob second: status = %d, want 429", rec.Code)
	}

	// Principal без Subject() — fallback на IP.
	plain := plainPrincipal{authorities: []string{"role:user"}}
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
}

// fieldSubjectPrincipal хранит subject полем, как auth.Principal: метод
// Subject() у него отсутствует, и subject должен читаться совместимым путём.
type fieldSubjectPrincipal struct {
	Subject string
	Roles   []string
}

func (p fieldSubjectPrincipal) Authorities() []string { return p.Roles }

func TestKeyBySubjectFieldPrincipal(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1, KeyBy: "subject"}, clk)
	const addr = "203.0.113.30:5555"

	alice := fieldSubjectPrincipal{Subject: "alice"}
	if rec := serve(l, newRequest(addr, "/", alice)); rec.Code != http.StatusOK {
		t.Fatalf("alice first: %d, want 200", rec.Code)
	}
	// Тот же subject с другого IP и из pointer-варианта — тот же бакет.
	bob := &fieldSubjectPrincipal{Subject: "alice"}
	if rec := serve(l, newRequest("203.0.113.31:1111", "/", bob)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("alice from other IP: %d, want 429", rec.Code)
	}
	// Другой subject — отдельный бакет.
	if rec := serve(l, newRequest(addr, "/", fieldSubjectPrincipal{Subject: "bob"})); rec.Code != http.StatusOK {
		t.Fatalf("bob: %d, want 200", rec.Code)
	}
}

func TestMiddlewareAfterAuth(t *testing.T) {
	clk := newTestClock()

	subject := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1, KeyBy: "subject"}, clk)
	if !subject.MiddlewareAfterAuth() {
		t.Fatal("key_by=subject must be placed after auth")
	}

	ip := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk)
	if ip.MiddlewareAfterAuth() {
		t.Fatal("key_by=ip must not require auth")
	}

	var nilLimiter *ratelimit.Limiter
	if nilLimiter.MiddlewareAfterAuth() {
		t.Fatal("nil limiter must not require auth")
	}
}

func TestRetryAfterWholeSeconds(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 0.5, Burst: 1}, clk)
	const addr = "192.0.2.55:1234"

	if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("first: status = %d, want 200", rec.Code)
	}
	rec := serve(l, newRequest(addr, "/", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second: status = %d, want 429", rec.Code)
	}
	if got := retryAfterSeconds(t, rec); got != 2 {
		t.Fatalf("Retry-After = %d, want 2", got)
	}

	// Через секунду накоплено 0,5 токена: до следующего — ровно 1 секунда.
	clk.Advance(time.Second)
	rec = serve(l, newRequest(addr, "/", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after 1s: status = %d, want 429", rec.Code)
	}
	if got := retryAfterSeconds(t, rec); got != 1 {
		t.Fatalf("Retry-After after 1s = %d, want 1", got)
	}

	// Ещё через секунду токен появляется.
	clk.Advance(time.Second)
	if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("after 2s: status = %d, want 200", rec.Code)
	}
}

func TestDefaults(t *testing.T) {
	t.Run("nil section", func(t *testing.T) {
		l, err := ratelimit.New(nil)
		if err != nil {
			t.Fatalf("New(nil) error = %v", err)
		}
		if l == nil {
			t.Fatal("New(nil) = nil, want limiter")
		}
	})

	t.Run("empty section", func(t *testing.T) {
		clk := newTestClock()
		l := mustLimiter(t, &ratelimit.Section{}, clk)
		addr := "192.0.2.30:1234"

		for i := 1; i <= 20; i++ {
			if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
				t.Fatalf("default burst, request %d: status = %d, want 200", i, rec.Code)
			}
		}
		if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("default burst exceeded: status = %d, want 429", rec.Code)
		}

		// RPS по умолчанию — 10: за 200 мс накапливается 2 токена.
		clk.Advance(200 * time.Millisecond)
		if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
			t.Fatalf("default rps refill: status = %d, want 200", rec.Code)
		}
	})

	t.Run("default key_by is ip", func(t *testing.T) {
		clk := newTestClock()
		l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk)
		const addr = "192.0.2.31:1234"
		if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
			t.Fatalf("first: status = %d, want 200", rec.Code)
		}
		if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("second: status = %d, want 429", rec.Code)
		}
	})
}

func TestNilClock(t *testing.T) {
	l, err := ratelimit.NewWithClock(&ratelimit.Section{RPS: 1, Burst: 1}, nil)
	if err != nil {
		t.Fatalf("NewWithClock(..., nil) error = %v", err)
	}
	const addr = "192.0.2.60:1234"
	if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusOK {
		t.Fatalf("first: status = %d, want 200", rec.Code)
	}
	if rec := serve(l, newRequest(addr, "/", nil)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second: status = %d, want 429", rec.Code)
	}
}

func TestNewErrors(t *testing.T) {
	clk := newTestClock()
	tests := []struct {
		name string
		cfg  *ratelimit.Section
	}{
		{name: "negative rps", cfg: &ratelimit.Section{RPS: -1, Burst: 1}},
		{name: "nan rps", cfg: &ratelimit.Section{RPS: math.NaN(), Burst: 1}},
		{name: "inf rps", cfg: &ratelimit.Section{RPS: math.Inf(1), Burst: 1}},
		{name: "negative burst", cfg: &ratelimit.Section{RPS: 1, Burst: -1}},
		{name: "unknown key_by", cfg: &ratelimit.Section{RPS: 1, Burst: 1, KeyBy: "header"}},
		{name: "uppercase key_by", cfg: &ratelimit.Section{RPS: 1, Burst: 1, KeyBy: "IP"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l, err := ratelimit.NewWithClock(tc.cfg, clk.Now)
			if err == nil {
				t.Fatalf("NewWithClock(%+v) = %v, want error", tc.cfg, l)
			}
			if l != nil {
				t.Fatalf("NewWithClock(%+v) limiter = %v, want nil on error", tc.cfg, l)
			}
		})
	}
}

func TestConcurrentRequests(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 10}, clk)

	var allowed atomic.Int64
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
		}()
	}
	wg.Wait()

	if got := allowed.Load(); got != 10 {
		t.Fatalf("allowed requests = %d, want exactly Burst (10)", got)
	}
}

func TestKeyByTrustedProxies(t *testing.T) {
	clk := newTestClock()
	withXFF := func(addr, xff string) *http.Request {
		r := newRequest(addr, "/", nil)
		r.Header.Set("X-Forwarded-For", xff)
		return r
	}

	// Без доверенных прокси X-Forwarded-For игнорируется: ключ — RemoteAddr,
	// поэтому разные XFF с одного peer делят один бакет.
	plain := mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk)
	if rec := serve(plain, withXFF("203.0.113.50:1111", "198.51.100.1")); rec.Code != http.StatusOK {
		t.Fatalf("first untrusted: status = %d, want 200", rec.Code)
	}
	if rec := serve(plain, withXFF("203.0.113.50:2222", "198.51.100.2")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second untrusted: status = %d, want 429", rec.Code)
	}

	// С доверенным прокси ключ берётся из XFF: разные клиенты независимы,
	// повтор одного клиента упирается в лимит.
	mw, err := web.TrustedProxies([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatalf("TrustedProxies: %v", err)
	}
	h := mw(mustLimiter(t, &ratelimit.Section{RPS: 1, Burst: 1}, clk).Middleware()(okHandler()))
	trusted := func(r *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	if rec := trusted(withXFF("10.1.1.1:1111", "198.51.100.1")); rec.Code != http.StatusOK {
		t.Fatalf("trusted client A: status = %d, want 200", rec.Code)
	}
	if rec := trusted(withXFF("10.1.1.1:1111", "198.51.100.2")); rec.Code != http.StatusOK {
		t.Fatalf("trusted client B: status = %d, want 200", rec.Code)
	}
	if rec := trusted(withXFF("10.2.2.2:1111", "198.51.100.1")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("trusted client A again: status = %d, want 429", rec.Code)
	}
	// Цепочка: ближайший к серверу хоп доверенный, клиент — первый
	// недоверенный справа.
	if rec := trusted(withXFF("10.3.3.3:1111", "198.51.100.2, 10.4.4.4")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("trusted chain for client B: status = %d, want 429", rec.Code)
	}
}

func TestLimiterAllowDirect(t *testing.T) {
	clk := newTestClock()
	l := mustLimiter(t, &ratelimit.Section{RPS: 2, Burst: 2, KeyBy: "subject"}, clk)

	if ok, retry := l.Allow("svc-a"); !ok || retry != 0 {
		t.Fatalf("1st Allow = (%v, %v), want (true, 0)", ok, retry)
	}
	if ok, retry := l.Allow("svc-a"); !ok || retry != 0 {
		t.Fatalf("2nd Allow = (%v, %v), want (true, 0)", ok, retry)
	}
	if ok, retry := l.Allow("svc-a"); ok || retry <= 0 {
		t.Fatalf("3rd Allow = (%v, %v), want (false, >0)", ok, retry)
	}
	if ok, _ := l.Allow("svc-b"); !ok {
		t.Fatal("independent key svc-b should be allowed")
	}
}
