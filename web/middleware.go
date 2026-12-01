package web

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/baibeicha/flecta/di"
	flectalog "github.com/baibeicha/flecta/log"
)

// ScopeFactory создаёт scope на запрос.
type ScopeFactory interface {
	NewScope(ctx context.Context) *di.Scope
}

// MWBodyLimit — идентификатор middleware лимита тела.
const MWBodyLimit = "body-limit"

// MWSecurityHeaders — идентификатор middleware базовых security-заголовков.
const MWSecurityHeaders = "security-headers"

// MWTrustedHosts — идентификатор middleware проверки заголовка Host.
const MWTrustedHosts = "trusted-hosts"

// maxRequestIDLen — максимальная длина принимаемого X-Request-ID.
const maxRequestIDLen = 64

// hstsValue — значение Strict-Transport-Security для TLS-ответов.
const hstsValue = "max-age=31536000; includeSubDomains"

// MiddlewareProvider — компонент, middleware которого сервер ставит
// в глобальную цепочку автоматически (CORS, rate limit и т.п.).
type MiddlewareProvider interface {
	Middleware() Middleware
}

// middlewarePriority — необязательный порядок глобальных middleware
// (меньше — снаружи).
type middlewarePriority interface {
	MiddlewarePriority() int
}

// middlewareAfterAuth — необязательный признак провайдера: его middleware
// должно выполняться после MWAuth (например, rate limit по subject, которому
// нужен principal из контекста). Все провайдеры с большим приоритетом также
// ставятся после auth, чтобы порядок MiddlewarePriority оставался монотонным.
type middlewareAfterAuth interface {
	MiddlewareAfterAuth() bool
}

// middlewareID — необязательный идентификатор провайдера (например, MWAuth),
// позволяющий модулям встраиваться в именованный слот без глобального реестра.
type middlewareID interface {
	MiddlewareID() string
}

// Recover превращает панику хендлера в 500.
func Recover() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("web: panic", "err", rec, "path", r.URL.Path, "stack", string(debug.Stack()))
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// RequestID проставляет X-Request-ID и кладёт его в контекст.
//
// Входящий X-Request-ID принимается, только если он непустой, не длиннее
// 64 байт и состоит из символов [A-Za-z0-9._-]. Иначе генерируется новый
// идентификатор: произвольный текст клиента (в том числе переводы строк) не
// попадает ни в заголовок ответа, ни в логи.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Request-ID")
			if !validRequestID(id) {
				id = uuid.New().String()
			}
			w.Header().Set("X-Request-ID", id)
			ctx := flectalog.WithID(r.Context(), id)
			ctx = WithRequestID(ctx, id)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// validRequestID проверяет формат X-Request-ID: [A-Za-z0-9._-]{1,64}.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// SecurityHeaders выставляет базовые защитные заголовки ответа:
//
//	X-Content-Type-Options: nosniff
//	Referrer-Policy: no-referrer
//	X-Frame-Options: DENY
//	Cross-Origin-Opener-Policy: same-origin
//	Strict-Transport-Security: max-age=31536000; includeSubDomains
//
// HSTS выставляется только для TLS-соединений (r.TLS != nil): по plaintext
// HTTP браузер его игнорирует, а за терминирующим TLS прокси заголовок должен
// добавлять сам прокси. Заголовки выставляются до вызова хендлера, поэтому
// действуют и на 404/405, и на ответы, записанные вручную.
func SecurityHeaders() Middleware {
	return SecurityHeadersWithCSP("")
}

// SecurityHeadersWithCSP — как SecurityHeaders, но выставляет
// Content-Security-Policy, если policy не пуст. CSP — opt-in: политика
// зависит от приложения (HTML, inline-скрипты, CDN).
func SecurityHeadersWithCSP(policy string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			if policy != "" {
				h.Set("Content-Security-Policy", policy)
			}
			if r.TLS != nil {
				h.Set("Strict-Transport-Security", hstsValue)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// TrustedHosts возвращает middleware, которое отвечает 400 на запросы с Host
// вне списка (защита от host-header poisoning). Пустой список (или список из
// одних пустых строк) отключает проверку.
//
// Элементы списка — имена хостов без порта, сравнение без учёта регистра и
// завершающей точки. Поддерживаются шаблоны "*.example.com" (любой поддомен,
// но не сам example.com) и "*" (любой хост). Порт из Host запроса
// отбрасывается, поэтому "example.com:8080" соответствует "example.com".
func TrustedHosts(hosts []string) Middleware {
	allowed := newHostList(hosts)
	if allowed == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !allowed.allows(normalizeHost(r.Host)) {
				http.Error(w, "untrusted host", http.StatusBadRequest)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// hostList — скомпилированный список доверенных Host.
type hostList struct {
	any      bool
	exact    map[string]struct{}
	suffixes []string
}

// newHostList компилирует список хостов; nil означает «проверка отключена».
func newHostList(hosts []string) *hostList {
	out := &hostList{exact: make(map[string]struct{}, len(hosts))}
	for _, raw := range hosts {
		host := normalizeHost(raw)
		if host == "" {
			continue
		}
		switch {
		case host == "*":
			out.any = true
		case strings.HasPrefix(host, "*."):
			out.suffixes = append(out.suffixes, strings.TrimPrefix(host, "*"))
		default:
			out.exact[host] = struct{}{}
		}
	}
	if !out.any && len(out.exact) == 0 && len(out.suffixes) == 0 {
		return nil
	}
	return out
}

// allows сообщает, входит ли Host в список. Пустой Host отклоняется: без него
// нельзя построить доверенный абсолютный URL.
func (l *hostList) allows(host string) bool {
	if l == nil {
		return true
	}
	if host == "" {
		return false
	}
	// Пустые метки (".", "..", ведущая точка) — невалидный Host; wildcard
	// не должен матчить такие значения.
	if strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	if l.any {
		return true
	}
	if _, ok := l.exact[host]; ok {
		return true
	}
	for _, suffix := range l.suffixes {
		// Пустой поддомен ("https://.example.com") не считается совпадением.
		if len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// normalizeHost приводит Host к нижнему регистру и убирает порт, скобки IPv6
// и завершающую точку.
func normalizeHost(raw string) string {
	host := strings.ToLower(strings.TrimSpace(raw))
	if host == "" {
		return ""
	}
	if strings.HasPrefix(host, "[") {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		} else if strings.HasSuffix(host, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		}
	} else if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(host, ".")
}

// AccessLog логирует каждый запрос.
func AccessLog(l *slog.Logger) Middleware {
	if l == nil {
		l = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			l.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"route", RoutePattern(r.Context()),
				"status", status,
				"dur", time.Since(start),
				"bytes", sw.bytes,
			)
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

// Unwrap даёт http.ResponseController и websocket.Accept доступ к исходному
// ResponseWriter: без него теряются Hijacker (WebSocket) и Flusher.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Scopes создаёт scope на каждый запрос и закрывает его после ответа.
func Scopes(factory ScopeFactory) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if factory == nil {
				next.ServeHTTP(w, r)
				return
			}
			sc := factory.NewScope(r.Context())
			ctx := WithScope(r.Context(), sc)
			defer func() {
				_ = sc.Close(context.WithoutCancel(r.Context()))
			}()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// BodyLimit ограничивает размер тела запроса.
func BodyLimit(n int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n > 0 && r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, n)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MWPosition — позиция глобального middleware относительно встроенного.
type MWPosition struct {
	after  string
	before string
}

// After вставляет middleware после указанного идентификатора.
func After(id string) MWPosition { return MWPosition{after: id} }

// Before вставляет middleware перед указанным идентификатором.
func Before(id string) MWPosition { return MWPosition{before: id} }

type globalMW struct {
	id  string
	mw  Middleware
	pos MWPosition
}

var (
	globalMWMu sync.Mutex
	globalMWs  []globalMW
)

// RegisterMiddleware регистрирует middleware глобально для всех серверов.
// Используется модулями (например, auth) для самостоятельной вставки.
func RegisterMiddleware(id string, mw Middleware, pos ...MWPosition) {
	globalMWMu.Lock()
	defer globalMWMu.Unlock()
	p := MWPosition{}
	if len(pos) > 0 {
		p = pos[0]
	}
	globalMWs = append(globalMWs, globalMW{id: id, mw: mw, pos: p})
}

// ResetMiddlewareRegistry очищает глобальный реестр (для тестов).
func ResetMiddlewareRegistry() {
	globalMWMu.Lock()
	defer globalMWMu.Unlock()
	globalMWs = nil
}

func applyGlobalMiddleware(r *Router) {
	globalMWMu.Lock()
	defer globalMWMu.Unlock()
	for _, gm := range globalMWs {
		switch {
		case gm.pos.after != "":
			r.RegisterMiddlewareAfter(gm.pos.after, gm.id, gm.mw)
		case gm.pos.before != "":
			r.RegisterMiddlewareBefore(gm.pos.before, gm.id, gm.mw)
		default:
			r.RegisterMiddleware(gm.id, gm.mw)
		}
	}
}
