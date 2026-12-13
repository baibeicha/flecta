// Package redis — распределённый rate limit на Redis для flecta/web.
//
// Лимитер реализует token bucket в общем Redis: поля tokens и last хранятся
// в хеше prefix+key и обновляются атомарно Lua-скриптом. Несколько
// экземпляров приложения видят один и тот же бакет, поэтому ограничивается
// суммарная частота, а не частота каждого процесса в отдельности:
//
//	client, err := redislimit.Connect(ctx, &redislimit.Section{Addr: "localhost:6379"})
//	if err != nil {
//		return err
//	}
//	defer client.Close()
//
//	l, err := redislimit.New(client, &redislimit.Section{RPS: 10, Burst: 20})
//	if err != nil {
//		return err
//	}
//	srv.Router().RegisterMiddleware("ratelimit", l.Middleware())
//
// Алгоритм атомарен и одинаков для всех клиентов: токены пополняются на
// (now-last)*rps, но не выше burst; если токенов не меньше единицы, один
// токен списывается и запрос пропускается, иначе middleware отвечает 429 с
// заголовком Retry-After = ceil((1-tokens)/rps) секунд (минимум 1). Скрипт
// сначала выполняется через EVALSHA, а при NOSCRIPT — через EVAL.
//
// Ключ бакета — prefix + "ip:" + IP либо prefix + "subject:" + subject.
// IP берётся из web.ClientIP (X-Forwarded-For принимается только от
// доверенных прокси), subject — из web.PrincipalFrom через необязательный
// интерфейс Subject() string. Если subject недоступен, используется IP;
// для key_by=subject middleware должен выполняться после аутентификации.
//
// Недоступность Redis не блокирует трафик: middleware пропускает запрос
// (fail-open), а Allow возвращает ошибку, чтобы вызывающий код мог учесть
// её сам. Health- и metrics-пути имеет смысл исключить через SkipPaths.
//
// Для DI вызовите Enable — он регистрирует секцию flecta.ratelimit.redis и
// компонент *Limiter. Сервер flecta сам поставит middleware в глобальную
// цепочку (web.MiddlewareProvider) с приоритетом 20:
//
//	redislimit.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil { ... }
//	l, err := app.Container().Resolve[*redislimit.Limiter]()
//
// Enable идемпотентен: повторные вызовы ничего не регистрируют заново.
//
// Секция называется flecta.ratelimit.redis. Если в том же приложении включён
// core-модуль web/ratelimit (секция flecta.ratelimit), strict-декодирование
// конфига отклонит вложенный ключ redis — включите flecta.Lenient() либо
// оставьте один из лимитеров.
package redis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web"
	"github.com/redis/go-redis/v9"
)

const (
	// DefaultAddr — адрес Redis по умолчанию.
	DefaultAddr = "localhost:6379"
	// DefaultPrefix — префикс ключей бакетов по умолчанию.
	DefaultPrefix = "flecta:rl:"
	// DefaultRPS — число токенов в секунду по умолчанию.
	DefaultRPS = 10.0
	// DefaultBurst — ёмкость бакета по умолчанию.
	DefaultBurst = 20
	// DefaultKeyBy — ключ лимита по умолчанию ("ip" или "subject").
	DefaultKeyBy = "ip"

	// ipPrefix и subjectPrefix разделяют пространства ключей, чтобы
	// subject, похожий на IP-адрес, не смешивался с чужим бакетом.
	ipPrefix      = "ip:"
	subjectPrefix = "subject:"

	// pingTimeout — таймаут проверки соединения в Connect.
	pingTimeout = 2 * time.Second
	// minTTL — минимальное время жизни хеша бакета.
	minTTL = 10 * time.Minute
	// maxTTL — верхняя граница TTL: защищает от переполнения time.Duration
	// при экстремально малом rps.
	maxTTL = 365 * 24 * time.Hour
	// retryAfterMax — верхняя граница Retry-After в секундах.
	retryAfterMax = int64(1<<31 - 1)
)

// bucketLua — token bucket, выполняемый в Redis атомарно.
//
// KEYS[1] — хеш бакета (prefix+key).
// ARGV[1] — текущее время, миллисекунды Unix.
// ARGV[2] — rps: токенов в секунду.
// ARGV[3] — burst: ёмкость бакета.
// ARGV[4] — TTL хеша в миллисекундах.
//
// Возвращает {allowed, retry_after_ms}: allowed = 1, если токен списан;
// иначе 0 и время до появления токена, округлённое вверх до миллисекунд.
// Lua-числа в ответе Redis превращаются в целые, поэтому retry_after
// передаётся в миллисекундах, а не в долях секунды.
const bucketLua = `
local now = tonumber(ARGV[1])
local rps = tonumber(ARGV[2])
local burst = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])

local state = redis.call('HMGET', KEYS[1], 'tokens', 'last')
local tokens = tonumber(state[1])
local last = tonumber(state[2])
if tokens == nil or last == nil then
  tokens = burst
  last = now
end

local elapsed = now - last
if elapsed > 0 then
  tokens = math.min(burst, tokens + elapsed * rps / 1000)
end

local allowed = 0
local retry = 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
else
  retry = math.ceil((1 - tokens) * 1000 / rps)
end

redis.call('HSET', KEYS[1], 'tokens', tokens, 'last', now)
redis.call('PEXPIRE', KEYS[1], ttl)
return {allowed, retry}
`

// bucketScript — тот же скрипт, подготовленный для EVALSHA с откатом на EVAL
// при NOSCRIPT (см. redis.Script.Run).
var bucketScript = redis.NewScript(bucketLua)

// Section — секция конфига flecta.ratelimit.redis.
//
// Значения по умолчанию проставляет config.Loader по тегам default, поэтому
// в файле конфига секцию можно не указывать целиком и не заполнять поля.
type Section struct {
	Addr      string        `json:"addr" default:"localhost:6379"`
	Username  string        `json:"username"`
	Password  config.Secret `json:"password"`
	DB        int           `json:"db" default:"0"`
	Prefix    string        `json:"prefix" default:"flecta:rl:"`
	RPS       float64       `json:"rps" default:"10"`
	Burst     int           `json:"burst" default:"20"`
	KeyBy     string        `json:"key_by" default:"ip"` // ip|subject
	SkipPaths []string      `json:"skip_paths"`
	// FailClosed меняет поведение при ошибке Redis: вместо fail-open
	// middleware отвечает 503. По умолчанию false (fail-open) — осознанный
	// выбор в пользу доступности; для security-критичных лимитов включите.
	FailClosed bool `json:"fail_closed" default:"false"`
	// TLS — параметры TLS-подключения к Redis (см. TLSSection). nil означает
	// plaintext, допустимый только для loopback либо при явном allow_insecure.
	TLS *TLSSection `json:"tls"`
}

// Limiter — распределённый token-bucket лимитер.
//
// После создания Limiter неизменяем и безопасен для конкурентного
// использования.
type Limiter struct {
	client      redis.Scripter
	prefix      string
	rps         float64
	burst       int
	keyBy       string
	skip        map[string]struct{}
	ttl         time.Duration
	now         func() time.Time
	failClosed  bool
	ownedClient io.Closer
	closeOnce   sync.Once
	closeErr    error
}

// Close закрывает внутренний клиент Redis, если он был создан через Enable/DI.
func (l *Limiter) Close() error {
	if l == nil {
		return nil
	}
	l.closeOnce.Do(func() {
		if l.ownedClient != nil {
			l.closeErr = l.ownedClient.Close()
		}
	})
	return l.closeErr
}

// Shutdown закрывает внутренний клиент Redis при остановке DI-контейнера.
func (l *Limiter) Shutdown(context.Context) error { return l.Close() }

// MiddlewareProvider гарантирует, что сервер поставит middleware лимитера в
// глобальную цепочку автоматически.
var _ web.MiddlewareProvider = (*Limiter)(nil)

// New создаёт лимитер поверх клиента Redis.
//
// Нулевые RPS, Burst, KeyBy и Prefix заменяются значениями по умолчанию
// (10, 20, "ip" и "flecta:rl:"); отрицательные, нечисловые или неизвестные
// значения — ошибка. Клиент не закрывается лимитером: владелец — вызывающий
// код (Connect возвращает новый клиент, его нужно закрыть).
func New(client redis.UniversalClient, cfg *Section) (*Limiter, error) {
	return NewWithClock(client, cfg, time.Now)
}

// NewWithClock — как New, но с подменяемыми часами (для тестов).
// Если now == nil, используются time.Now.
func NewWithClock(client redis.UniversalClient, cfg *Section, now func() time.Time) (*Limiter, error) {
	if client == nil {
		return nil, errors.New("ratelimit/redis: nil redis client")
	}
	if now == nil {
		now = time.Now
	}

	section := Section{}
	if cfg != nil {
		section = *cfg
	}
	if section.Prefix == "" {
		section.Prefix = DefaultPrefix
	}
	if section.RPS == 0 {
		section.RPS = DefaultRPS
	}
	if section.Burst == 0 {
		section.Burst = DefaultBurst
	}
	if section.KeyBy == "" {
		section.KeyBy = DefaultKeyBy
	}

	switch {
	case math.IsNaN(section.RPS) || math.IsInf(section.RPS, 0) || section.RPS <= 0:
		return nil, fmt.Errorf("ratelimit/redis: rps must be a positive finite number, got %v", section.RPS)
	case section.Burst < 0:
		return nil, fmt.Errorf("ratelimit/redis: burst must be positive, got %d", section.Burst)
	case section.KeyBy != "ip" && section.KeyBy != "subject":
		return nil, fmt.Errorf("ratelimit/redis: key_by must be %q or %q, got %q", "ip", "subject", section.KeyBy)
	}

	skip := make(map[string]struct{}, len(section.SkipPaths))
	for _, p := range section.SkipPaths {
		if p = strings.TrimSpace(p); p != "" {
			skip[p] = struct{}{}
		}
	}

	return &Limiter{
		client:     client,
		prefix:     section.Prefix,
		rps:        section.RPS,
		burst:      section.Burst,
		keyBy:      section.KeyBy,
		skip:       skip,
		ttl:        bucketTTL(section.RPS, section.Burst),
		now:        now,
		failClosed: section.FailClosed,
	}, nil
}

// MiddlewarePriority ставит лимитер после CORS.
func (l *Limiter) MiddlewarePriority() int { return 20 }

// MiddlewareAfterAuth сообщает серверу, что лимитер с key_by=subject должен
// стоять после MWAuth: иначе principal ещё не в контексте, и ключ молча
// деградирует до IP. Сервер web учитывает этот признак при вставке
// провайдеров (MiddlewareProvider).
func (l *Limiter) MiddlewareAfterAuth() bool {
	return l != nil && l.keyBy == "subject"
}

// Middleware возвращает middleware, ограничивающее частоту запросов.
//
// Запросы из SkipPaths проходят без обращения к Redis. При ошибке Redis
// запрос пропускается (fail-open): недоступность лимитера не должна
// останавливать сервис. Превышение лимита — 429 с Retry-After и JSON-телом
// web.StatusError.
//
// Nil-лимитер пропускает все запросы.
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

			allowed, retryAfter, err := l.Allow(r.Context(), l.requestKey(r))
			if err != nil {
				if l.failClosed {
					// Fail-closed: недоступность Redis — 503, а не пропуск.
					w.Header().Set("Retry-After", "1")
					web.WriteError(w, r, web.StatusError(http.StatusServiceUnavailable, "rate limiter unavailable"))
					return
				}
				// fail-open: ошибка Redis не должна ломать обслуживание.
				next.ServeHTTP(w, r)
				return
			}
			if !allowed {
				w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSeconds(retryAfter), 10))
				web.WriteError(w, r, web.StatusError(http.StatusTooManyRequests, "rate limit exceeded"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Allow списывает токен для ключа key и сообщает, разрешён ли запрос.
//
// key — логическая часть ключа бакета: Allow(ctx, "user:42") обратится к
// prefix+"user:42". Middleware использует "ip:"+IP и "subject:"+subject.
// При отказе retryAfter — время до появления следующего токена (минимум
// одна миллисекунда при положительном rps); при разрешении — 0.
//
// Nil-лимитер разрешает запрос. Пустой ключ — ошибка. Ошибки Redis
// возвращаются обёрнутыми, чтобы вызывающий код мог отличить сбой от
// превышения лимита.
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if l == nil {
		return true, 0, nil
	}
	if key == "" {
		return false, 0, errors.New("ratelimit/redis: empty key")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	now := l.now()
	raw, err := bucketScript.Run(ctx, l.client, []string{l.prefix + key},
		now.UnixMilli(), l.rps, l.burst, l.ttl.Milliseconds()).Slice()
	if err != nil {
		return false, 0, fmt.Errorf("ratelimit/redis: allow %q: %w", key, err)
	}
	allowed, retryAfter, err := parseReply(raw)
	if err != nil {
		return false, 0, fmt.Errorf("ratelimit/redis: allow %q: %w", key, err)
	}
	return allowed, retryAfter, nil
}

// parseReply разбирает ответ Lua: {allowed, retry_after_ms}. Redis отдаёт
// числа Lua как целые; float64 принимается на случай эмуляции в тестах.
func parseReply(raw []any) (bool, time.Duration, error) {
	if len(raw) != 2 {
		return false, 0, fmt.Errorf("unexpected eval reply length %d, want 2", len(raw))
	}
	allowed, err := replyInt64(raw[0])
	if err != nil {
		return false, 0, fmt.Errorf("allowed: %w", err)
	}
	retryMS, err := replyInt64(raw[1])
	if err != nil {
		return false, 0, fmt.Errorf("retry delay: %w", err)
	}
	if retryMS < 0 {
		retryMS = 0
	}
	return allowed != 0, time.Duration(retryMS) * time.Millisecond, nil
}

// replyInt64 приводит элемент ответа Redis к int64.
func replyInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case float64:
		return int64(n), nil
	case string:
		parsed, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("unexpected reply element %q: %w", n, err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("unexpected reply element type %T", v)
	}
}

// retryAfterSeconds переводит задержку в целые секунды для заголовка
// Retry-After: округление вверх, минимум одна секунда.
func retryAfterSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 1
	}
	secs := int64(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	if secs > retryAfterMax {
		secs = retryAfterMax
	}
	return secs
}

// requestKey строит логический ключ бакета для запроса: subject (если
// настроен и доступен) либо IP клиента.
func (l *Limiter) requestKey(r *http.Request) string {
	ip := clientIP(r)
	if l.keyBy == "subject" {
		if p, ok := web.PrincipalFrom(r.Context()); ok {
			if subject := principalSubject(p); subject != "" {
				return subjectPrefix + subject
			}
		}
	}
	return ipPrefix + ip
}

type subjectFieldInfo struct {
	ok    bool
	index []int
}

var subjectFieldCache sync.Map // map[reflect.Type]subjectFieldInfo

// principalSubject возвращает subject principal: сначала через быстрый путь
// интерфейсов Subject() / GetSubject(), затем (с кэшированием метаданных типа)
// через строковое поле Subject (так устроен auth.Principal). Reflect нужен,
// чтобы не зависеть от модуля auth; для principal без subject возвращается "".
func principalSubject(p web.Principal) string {
	if p == nil {
		return ""
	}
	if s, ok := p.(interface{ Subject() string }); ok {
		return strings.TrimSpace(s.Subject())
	}
	if s, ok := p.(interface{ GetSubject() string }); ok {
		return strings.TrimSpace(s.GetSubject())
	}

	t := reflect.TypeOf(p)
	info, ok := subjectFieldCache.Load(t)
	if !ok {
		info = resolveSubjectField(t)
		subjectFieldCache.Store(t, info)
	}
	fi := info.(subjectFieldInfo)
	if !fi.ok {
		return ""
	}

	v := reflect.ValueOf(p)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	return strings.TrimSpace(v.FieldByIndex(fi.index).String())
}

func resolveSubjectField(t reflect.Type) subjectFieldInfo {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return subjectFieldInfo{}
	}
	f, ok := t.FieldByName("Subject")
	if !ok || f.Type.Kind() != reflect.String || !f.IsExported() {
		return subjectFieldInfo{}
	}
	return subjectFieldInfo{ok: true, index: f.Index}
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

// bucketTTL — время жизни хеша бакета. Ключ должен жить не меньше, чем нужно
// на полное пополнение: истёкший бакет начал бы с полной ёмкости и пропустил
// лишний burst. Верхняя граница защищает от переполнения time.Duration.
func bucketTTL(rps float64, burst int) time.Duration {
	refill := float64(burst) / rps * float64(time.Second)
	if refill > float64(maxTTL) {
		refill = float64(maxTTL)
	}
	ttl := time.Duration(refill) + time.Minute
	if ttl < minTTL {
		ttl = minTTL
	}
	if ttl > maxTTL {
		ttl = maxTTL
	}
	return ttl
}

// Connect создаёт клиент go-redis и проверяет соединение Ping'ом с таймаутом
// 2s. При сбое Ping клиент закрывается, чтобы не оставлять пул соединений.
//
// Транспорт проверяется до сети (см. optionsFromSection): TLS из секции либо
// loopback-адрес; plaintext вне loopback допускается только при явном
// allow_insecure.
func Connect(ctx context.Context, cfg *Section) (*redis.Client, error) {
	opts, err := optionsFromSection(cfg)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	client := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ratelimit/redis: ping %s: %w", opts.Addr, err)
	}
	return client, nil
}

type moduleKey struct{}

// Module возвращает stateless-бандл ratelimit/redis (секция flecta.ratelimit.redis и *Limiter).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("ratelimit.redis")),
		flecta.Of(newFromSection),
	)
}

// Enable регистрирует секцию flecta.ratelimit.redis и компонент *Limiter в
// flecta. Идемпотентен до вызова flecta.ResetRegistry.
//
// Секция не вложена в flecta.http.ratelimit: strict-декодирование flecta.http
// не допускает незнакомых вложенных ключей.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// newFromSection создаёт лимитер по секции flecta.ratelimit.redis: подключается
// к Redis и проверяет его доступность до создания лимитера.
func newFromSection(ctx context.Context, cfg *Section) (*Limiter, error) {
	client, err := Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	l, err := New(client, cfg)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	l.ownedClient = client
	return l, nil
}
