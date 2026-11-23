package web

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/baibeicha/flecta/di"
)

type scopeKey struct{}

// WithScope кладёт scope запроса в контекст.
func WithScope(ctx context.Context, s *di.Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// Scope возвращает scope текущего запроса (nil, если middleware не включён).
func Scope(ctx context.Context) *di.Scope {
	if v, ok := ctx.Value(scopeKey{}).(*di.Scope); ok {
		return v
	}
	return nil
}

type requestKey struct{}

// WithRequest кладёт *http.Request в контекст (для хендлеров без writer).
func WithRequest(ctx context.Context, r *http.Request) context.Context {
	return context.WithValue(ctx, requestKey{}, r)
}

// Request возвращает текущий *http.Request.
func Request(ctx context.Context) *http.Request {
	r, _ := ctx.Value(requestKey{}).(*http.Request)
	return r
}

type responseKey struct{}

// WithResponse кладёт writer в контекст (для SSE, upload, raw-хендлеров).
func WithResponse(ctx context.Context, w http.ResponseWriter) context.Context {
	return context.WithValue(ctx, responseKey{}, w)
}

// Response возвращает writer текущего запроса.
func Response(ctx context.Context) http.ResponseWriter {
	w, _ := ctx.Value(responseKey{}).(http.ResponseWriter)
	return w
}

type requestIDKey struct{}

// WithRequestID кладёт идентификатор запроса в контекст.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFrom возвращает идентификатор запроса из контекста.
func RequestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey{}).(string); ok {
		return v
	}
	return ""
}

// MWClientIP — идентификатор middleware клиентского IP.
const MWClientIP = "client-ip"

type trustedProxiesKey struct{}

// TrustedProxies возвращает middleware, которое кладёт запрос и разобранный
// список доверенных прокси (IP и CIDR) в контекст — его использует ClientIP.
// Сервер подключает такое middleware сам из HTTPSection.TrustedProxies.
//
// Пустые элементы списка игнорируются, остальные должны быть IP-адресом или
// CIDR-сетью; иначе возвращается ошибка.
func TrustedProxies(cidrs []string) (Middleware, error) {
	trust, err := parseTrustedProxies(cidrs)
	if err != nil {
		return nil, err
	}
	return clientIPMiddleware(trust), nil
}

// clientIPMiddleware кладёт запрос в контекст (нужен и ClientIP, и
// middleware вне диспетчера) и, если есть, список доверенных прокси.
func clientIPMiddleware(trust *trustedProxies) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := WithRequest(r.Context(), r)
			if trust != nil {
				ctx = context.WithValue(ctx, trustedProxiesKey{}, trust)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ClientIP возвращает IP-адрес клиента с учётом доверенных прокси.
//
// Без настроенных доверенных прокси (HTTPSection.TrustedProxies) это host из
// RemoteAddr, а X-Forwarded-For полностью игнорируется. Если непосредственный
// peer доверенный, заголовок просматривается справа налево — от ближайшего
// прокси к клиенту — и возвращается первый недоверенный адрес; поэтому
// подделанные клиентом значения в начале XFF не принимаются. Если доверенными
// оказались все адреса цепочки, возвращается самый левый.
//
// Пустая строка означает, что адрес неизвестен.
func ClientIP(ctx context.Context) string {
	req := Request(ctx)
	if req == nil {
		return ""
	}
	peer := remoteHost(req.RemoteAddr)
	if peer == "" {
		return ""
	}
	trust, _ := ctx.Value(trustedProxiesKey{}).(*trustedProxies)
	addr, err := netip.ParseAddr(peer)
	if trust == nil || err != nil || !trust.contains(addr) {
		return peer
	}

	chain := forwardedFor(req)
	client := peer
	for i := len(chain) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(chain[i])
		if err != nil {
			// Мусор в цепочке: дальше влево доверять нельзя.
			break
		}
		client = addr.Unmap().String()
		if !trust.contains(addr) {
			return client
		}
	}
	return client
}

// trustedProxies — разобранный список доверенных прокси.
type trustedProxies struct {
	prefixes []netip.Prefix
}

func parseTrustedProxies(entries []string) (*trustedProxies, error) {
	var t trustedProxies
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			t.prefixes = append(t.prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("web: trusted proxy %q is not an IP address or CIDR", entry)
		}
		addr = addr.Unmap()
		bits := 32
		if addr.Is6() {
			bits = 128
		}
		t.prefixes = append(t.prefixes, netip.PrefixFrom(addr, bits))
	}
	if len(t.prefixes) == 0 {
		return nil, nil
	}
	return &t, nil
}

// contains сообщает, входит ли адрес в доверенные сети.
func (t *trustedProxies) contains(addr netip.Addr) bool {
	if t == nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range t.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// forwardedFor разбирает X-Forwarded-For (в том числе несколько заголовков)
// в цепочку хопов в исходном порядке: от клиента к прокси.
func forwardedFor(req *http.Request) []string {
	var out []string
	for _, header := range req.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// remoteHost возвращает host из RemoteAddr без порта.
func remoteHost(remoteAddr string) string {
	addr := strings.TrimSpace(remoteAddr)
	if addr == "" {
		return ""
	}
	if hostPort, err := netip.ParseAddrPort(addr); err == nil {
		return hostPort.Addr().String()
	}
	// Адрес без порта (например, "::1") оставляем как есть.
	if a, err := netip.ParseAddr(addr); err == nil {
		return a.String()
	}
	return ""
}
