// Package ratelimit — middleware ограничения частоты запросов.
//
// Лимитер использует token bucket на каждый ключ (IP-адрес или subject
// principal), пополняет токены лениво по времени и не запускает фоновых
// горутин. Конфигурация — секция flecta.http.ratelimit.
//
// IP клиента определяется web.ClientIP: X-Forwarded-For принимается только
// от доверенных прокси сервера (HTTPSection.TrustedProxies).
package ratelimit

import (
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
)

const (
	defaultRPS   = 10.0
	defaultBurst = 20
	defaultKeyBy = "ip"

	// idleTTL — сколько полный бакет может простаивать до удаления.
	idleTTL = 10 * time.Minute
	// cleanupInterval — минимальный интервал между проходами чистки.
	cleanupInterval = time.Minute
	// maxRetryAfter — верхняя граница Retry-After в секундах.
	maxRetryAfter = int64(1<<31 - 1)
)

// Section — секция конфига flecta.http.ratelimit.
type Section struct {
	RPS       float64  `json:"rps" default:"10"`
	Burst     int      `json:"burst" default:"20"`
	KeyBy     string   `json:"key_by" default:"ip" validate:"oneof=ip subject"`
	SkipPaths []string `json:"skip_paths"`
}

// Limiter — потокобезопасный token-bucket лимитер.
type Limiter struct {
	rps   float64
	burst int
	keyBy string
	skip  map[string]struct{}
	now   func() time.Time

	mu          sync.Mutex
	buckets     map[string]*bucket
	lastCleanup time.Time
}

// bucket — состояние одного ключа.
type bucket struct {
	tokens float64
	last   time.Time // момент последнего пополнения
	seen   time.Time // момент последнего обращения
}

// New создаёт лимитер по конфигурации.
//
// Нулевые RPS, Burst и KeyBy заменяются значениями по умолчанию
// (10, 20 и "ip"). Отрицательные или нечисловые значения — ошибка.
func New(cfg *Section) (*Limiter, error) {
	return NewWithClock(cfg, time.Now)
}

// NewWithClock — как New, но с подменяемыми часами (для тестов).
// Если now == nil, используются time.Now.
func NewWithClock(cfg *Section, now func() time.Time) (*Limiter, error) {
	if now == nil {
		now = time.Now
	}

	section := Section{}
	if cfg != nil {
		section = *cfg
	}
	if section.RPS == 0 {
		section.RPS = defaultRPS
	}
	if section.Burst == 0 {
		section.Burst = defaultBurst
	}
	if section.KeyBy == "" {
		section.KeyBy = defaultKeyBy
	}

	switch {
	case math.IsNaN(section.RPS) || math.IsInf(section.RPS, 0) || section.RPS <= 0:
		return nil, fmt.Errorf("ratelimit: rps must be a positive finite number, got %v", section.RPS)
	case section.Burst <= 0:
		return nil, fmt.Errorf("ratelimit: burst must be positive, got %d", section.Burst)
	case section.KeyBy != "ip" && section.KeyBy != "subject":
		return nil, fmt.Errorf("ratelimit: key_by must be %q or %q, got %q", "ip", "subject", section.KeyBy)
	}

	skip := make(map[string]struct{}, len(section.SkipPaths))
	for _, p := range section.SkipPaths {
		if p = strings.TrimSpace(p); p != "" {
			skip[p] = struct{}{}
		}
	}

	l := &Limiter{
		rps:     section.RPS,
		burst:   section.Burst,
		keyBy:   section.KeyBy,
		skip:    skip,
		now:     now,
		buckets: make(map[string]*bucket),
	}
	l.lastCleanup = now()
	return l, nil
}

// Allow consumes one token for key and reports whether the request is permitted.
// If rejected, retryAfter indicates how long to wait before the next token becomes available.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	allowed, secs := l.take(key, l.now())
	if allowed {
		return true, 0
	}
	return false, time.Duration(secs) * time.Second
}

// Middleware возвращает middleware, ограничивающее частоту запросов.
// MiddlewarePriority ставит лимитер после CORS.
func (l *Limiter) MiddlewarePriority() int { return 20 }

// MiddlewareAfterAuth сообщает серверу, что лимитер с key_by=subject должен
// стоять после MWAuth: иначе principal ещё не в контексте, и ключ молча
// деградирует до IP. Сервер web учитывает этот признак при вставке
// провайдеров (MiddlewareProvider).
func (l *Limiter) MiddlewareAfterAuth() bool {
	return l != nil && l.keyBy == "subject"
}

func (l *Limiter) Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if l == nil {
				next.ServeHTTP(w, r)
				return
			}
			if _, ok := l.skip[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}

			allowed, retryAfter := l.take(l.key(r), l.now())
			if !allowed {
				w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
				web.WriteError(w, r, web.StatusError(http.StatusTooManyRequests, "rate limit exceeded"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// take списывает один токен и возвращает признак разрешения и Retry-After
// в целых секундах (минимум 1).
func (l *Limiter) take(key string, now time.Time) (bool, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.cleanupLocked(now)

	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: float64(l.burst), last: now, seen: now}
		l.buckets[key] = b
	} else {
		b.refill(l.rps, l.burst, now)
		b.seen = now
	}

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}

	// До следующего токена остаётся (1 - tokens) / rps секунд; округляем
	// вверх до целых секунд и не отдаём меньше единицы.
	secs := int64(math.Ceil((1 - b.tokens) / l.rps))
	if secs < 1 {
		secs = 1
	}
	if secs > maxRetryAfter {
		secs = maxRetryAfter
	}
	return false, secs
}

// refill лениво пополняет бакет токенами за прошедшее время.
func (b *bucket) refill(rps float64, burst int, now time.Time) {
	elapsed := now.Sub(b.last)
	if elapsed <= 0 {
		if elapsed < 0 {
			// Часы ушли назад: не начисляем токены и сдвигаем базу,
			// чтобы не «заработать» их при следующем скачке вперёд.
			b.last = now
		}
		return
	}
	b.tokens = math.Min(float64(burst), b.tokens+elapsed.Seconds()*rps)
	b.last = now
}

// cleanupLocked удаляет полные и давно неиспользованные бакеты.
// Проход выполняется не чаще раза в минуту, под тем же мьютексом и без
// фоновых горутин.
func (l *Limiter) cleanupLocked(now time.Time) {
	if now.Sub(l.lastCleanup) < cleanupInterval {
		return
	}
	l.lastCleanup = now

	for key, b := range l.buckets {
		tokens := b.tokens
		if elapsed := now.Sub(b.last); elapsed > 0 {
			tokens = math.Min(float64(l.burst), tokens+elapsed.Seconds()*l.rps)
		}
		if tokens >= float64(l.burst) && now.Sub(b.seen) > idleTTL {
			delete(l.buckets, key)
		}
	}
}

// key строит ключ бакета: subject (если настроен и доступен) либо IP.
func (l *Limiter) key(r *http.Request) string {
	ip := clientIP(r)
	if l.keyBy == "subject" {
		if p, ok := web.PrincipalFrom(r.Context()); ok {
			if subject := principalSubject(p); subject != "" {
				return "subject:" + subject
			}
		}
	}
	return "ip:" + ip
}

// principalSubject возвращает subject principal: сначала через метод
// Subject() (как в web.Principal-совместимых типах), затем через поле Subject
// (так устроен auth.Principal). Reflect нужен, чтобы не зависеть от модуля
// auth; для principal без subject возвращается пустая строка.
func principalSubject(p web.Principal) string {
	if s, ok := p.(interface{ Subject() string }); ok {
		return strings.TrimSpace(s.Subject())
	}
	v := reflect.ValueOf(p)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return ""
	}
	f := v.FieldByName("Subject")
	if !f.IsValid() || f.Kind() != reflect.String || !f.CanInterface() {
		return ""
	}
	return strings.TrimSpace(f.String())
}

// clientIP возвращает IP клиента по правилам web.ClientIP: X-Forwarded-For
// принимается только от доверенных прокси сервера.
//
// Middleware лимитера может стоять раньше диспетчера web, поэтому при
// отсутствии *http.Request в контексте запрос кладётся туда явно — иначе
// web.ClientIP не увидит RemoteAddr и заголовков.
func clientIP(r *http.Request) string {
	ctx := r.Context()
	if web.Request(ctx) == nil {
		ctx = web.WithRequest(ctx, r)
	}
	if ip := web.ClientIP(ctx); ip != "" {
		return ip
	}
	return "unknown"
}

type moduleKey struct{}

// Module возвращает stateless-бандл модуля rate limit (секция flecta.ratelimit и *Limiter).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("ratelimit")),
		flecta.Of(New),
	)
}

// Enable регистрирует модуль: секцию flecta.ratelimit и *Limiter.
// Идемпотентен до вызова flecta.ResetRegistry.
//
// Секция вынесена на верхний уровень, а не в flecta.http.ratelimit:
// strict-декодирование flecta.http не допускает незнакомых вложенных ключей.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
