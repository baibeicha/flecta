// Package cors — CORS-middleware для flecta/web.
//
// Настройки берутся из секции flecta.http.cors (Section). Поддерживаются
// три вида записей в Section.AllowedOrigins:
//
//	"*"                       — разрешён любой origin;
//	"https://app.example.com" — точное совпадение (без учёта регистра);
//	"https://*.example.com"   — wildcard-шаблон.
//
// По умолчанию AllowedOrigins пуст: CORS выключен, и ответы не получают
// Access-Control-Allow-Origin (явное перечисление origin обязательно). Пустой
// список вместе с allow_credentials — ошибка New: иначе политика была бы
// бессмысленной (браузер не отдаёт cookie без Allow-Origin).
//
// Шаблон с "*" сравнивается по префиксу и суффиксу, поэтому
// "https://*.example.com" подходит и для "https://api.example.com",
// и для "https://a.b.example.com" (поддомен любого уровня). При этом
// "https://example.com" и "https://evilexample.com" не подходят: суффикс
// шаблона включает точку перед доменом, а пустой поддомен не допускается.
//
// Заголовок Vary: Origin выставляется на каждый ответ (в том числе когда
// Origin в запросе нет). Origin вне allow-list не отражается: ответ уходит без
// Access-Control-Allow-Origin, и браузер отбрасывает его. Значения Origin,
// которые не являются корректным origin (scheme://host[:port]), не принимаются
// даже при wildcard-шаблоне.
//
// Использование:
//
//	cors.Enable() // регистрирует flecta.http.cors и компонент *cors.CORS
//
//	c, err := cors.New(&cors.Section{AllowedOrigins: []string{"https://app.example.com"}})
//	if err != nil {
//		return err
//	}
//	handler := c.Middleware()(mux)
package cors

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
)

// Section — секция конфига flecta.http.cors.
//
// AllowedOrigins по умолчанию пуст — CORS выключен. Для включения перечислите
// origin'ы явно (или "*" для публичного API без credentials).
type Section struct {
	AllowedOrigins   []string      `json:"allowed_origins"`
	AllowedMethods   []string      `json:"allowed_methods" default:"GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS"`
	AllowedHeaders   []string      `json:"allowed_headers" default:"Content-Type,Authorization"`
	ExposedHeaders   []string      `json:"exposed_headers"`
	AllowCredentials bool          `json:"allow_credentials" default:"false"`
	MaxAge           time.Duration `json:"max_age" default:"5m"`
}

// Ошибки конфигурации CORS.
var (
	// ErrWildcardCredentials возвращается, когда AllowCredentials=true
	// сочетается с wildcard-origin "*": браузеры запрещают такую комбинацию.
	ErrWildcardCredentials = errors.New(`cors: allow_credentials cannot be combined with wildcard origin "*"`)

	// ErrCredentialsWithoutOrigins возвращается, когда AllowCredentials=true,
	// но ни одного явного origin не задано: политика разрешала бы credentials
	// без единого доверенного источника.
	ErrCredentialsWithoutOrigins = errors.New("cors: allow_credentials requires explicit allowed_origins")

	// ErrInvalidOriginPattern возвращается для шаблона origin, который
	// содержит более одного "*".
	ErrInvalidOriginPattern = errors.New("cors: invalid origin pattern")
)

// originPattern — wildcard-шаблон origin, разложенный на префикс и суффикс.
type originPattern struct {
	prefix string
	suffix string
}

// CORS — скомпилированная конфигурация CORS.
type CORS struct {
	anyOrigin bool
	exact     map[string]struct{}
	patterns  []originPattern

	allowMethods     string
	allowHeaders     string
	exposeHeaders    string
	allowCredentials bool
	maxAgeSeconds    int64
}

// New компилирует секцию в middleware. nil означает конфигурацию по умолчанию:
// CORS выключен (пустой AllowedOrigins), стандартные методы и заголовки,
// MaxAge 5m. Пустые значения в списках отбрасываются, методы приводятся к
// верхнему регистру, заголовки — к каноническому виду.
//
// Если AllowCredentials=true и в AllowedOrigins есть "*", возвращается
// ErrWildcardCredentials. Если AllowCredentials=true и ни одного явного origin
// нет, возвращается ErrCredentialsWithoutOrigins.
func New(cfg *Section) (*CORS, error) {
	if cfg == nil {
		cfg = &Section{
			AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"},
			AllowedHeaders: []string{"Content-Type", "Authorization"},
			MaxAge:         5 * time.Minute,
		}
	}

	c := &CORS{
		exact:            make(map[string]struct{}, len(cfg.AllowedOrigins)),
		allowCredentials: cfg.AllowCredentials,
	}

	for _, raw := range cfg.AllowedOrigins {
		origin := normalizeOrigin(raw)
		if origin == "" {
			continue
		}
		if origin == "*" {
			c.anyOrigin = true
			continue
		}
		if strings.Contains(origin, "*") {
			if strings.Count(origin, "*") != 1 {
				return nil, fmt.Errorf("%w: %q", ErrInvalidOriginPattern, raw)
			}
			i := strings.IndexByte(origin, '*')
			c.patterns = append(c.patterns, originPattern{
				prefix: origin[:i],
				suffix: origin[i+1:],
			})
			continue
		}
		c.exact[origin] = struct{}{}
	}

	if c.anyOrigin && cfg.AllowCredentials {
		return nil, ErrWildcardCredentials
	}
	if cfg.AllowCredentials && len(c.exact) == 0 && len(c.patterns) == 0 {
		return nil, ErrCredentialsWithoutOrigins
	}

	c.allowMethods = normalizeMethods(cfg.AllowedMethods)
	c.allowHeaders = normalizeHeaders(cfg.AllowedHeaders)
	c.exposeHeaders = normalizeHeaders(cfg.ExposedHeaders)
	if cfg.MaxAge > 0 {
		c.maxAgeSeconds = int64(cfg.MaxAge / time.Second)
	}
	return c, nil
}

// Middleware возвращает CORS-middleware.
// MiddlewarePriority ставит CORS раньше остальных глобальных middleware.
func (c *CORS) MiddlewarePriority() int { return 10 }

func (c *CORS) Middleware() web.Middleware {
	if c == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Ответ зависит от Origin в любом случае — и когда заголовок есть,
			// и когда его нет: промежуточный кэш не должен переиспользовать
			// ответ между такими запросами.
			addVary(w.Header(), "Origin")

			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}

			allowed := c.allowOrigin(origin)
			if !allowed {
				// Запрещённый preflight: 204 без CORS-заголовков (не 403).
				if isPreflight(r) {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			if isPreflight(r) {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", c.responseOrigin(origin))
				if c.allowMethods != "" {
					h.Set("Access-Control-Allow-Methods", c.allowMethods)
				}
				if c.allowHeaders != "" {
					h.Set("Access-Control-Allow-Headers", c.allowHeaders)
				}
				if c.allowCredentials {
					h.Set("Access-Control-Allow-Credentials", "true")
				}
				if c.maxAgeSeconds > 0 {
					h.Set("Access-Control-Max-Age", strconv.FormatInt(c.maxAgeSeconds, 10))
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}

			h := w.Header()
			h.Set("Access-Control-Allow-Origin", c.responseOrigin(origin))
			if c.allowCredentials {
				h.Set("Access-Control-Allow-Credentials", "true")
			}
			if c.exposeHeaders != "" {
				h.Set("Access-Control-Expose-Headers", c.exposeHeaders)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// allowOrigin проверяет origin по точному списку и wildcard-шаблонам.
// Произвольная строка из заголовка Origin не принимается и не отражается:
// значение обязано быть синтаксически корректным origin (scheme://host[:port]).
// Конфигурация "*" разрешает любой origin, но отвечает заголовком "*" (без
// отражения значения запроса).
func (c *CORS) allowOrigin(origin string) bool {
	if c.anyOrigin {
		return true
	}
	o, ok := parseOrigin(origin)
	if !ok {
		return false
	}
	if _, ok := c.exact[o]; ok {
		return true
	}
	for _, p := range c.patterns {
		if len(o) <= len(p.prefix)+len(p.suffix) {
			// Пустой поддомен ("https://.example.com") не считается совпадением.
			continue
		}
		if strings.HasPrefix(o, p.prefix) && strings.HasSuffix(o, p.suffix) {
			return true
		}
	}
	return false
}

// parseOrigin проверяет, что значение Origin — корректный origin
// (scheme://host[:port]) без userinfo, пути, query и fragment, и возвращает
// нормализованный вид (нижний регистр) для сравнения с allow-list.
func parseOrigin(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", false
	}
	if p := u.EscapedPath(); p != "" && p != "/" {
		return "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), true
}

// responseOrigin выбирает значение Access-Control-Allow-Origin:
// "*" для wildcard-конфигурации, иначе — эхо origin запроса.
func (c *CORS) responseOrigin(origin string) string {
	if c.anyOrigin {
		return "*"
	}
	return origin
}

// isPreflight сообщает, является ли запрос CORS-preflight.
func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
}

// normalizeOrigin приводит origin к виду, пригодному для сравнения:
// нижний регистр, без пробелов и завершающего "/".
func normalizeOrigin(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "/")
}

// normalizeMethods отбрасывает пустые значения, приводит методы к верхнему
// регистру и убирает дубли, сохраняя порядок.
func normalizeMethods(in []string) string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		m := strings.ToUpper(strings.TrimSpace(raw))
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return strings.Join(out, ", ")
}

// normalizeHeaders отбрасывает пустые значения, приводит имена заголовков
// к каноническому виду и убирает дубли без учёта регистра.
func normalizeHeaders(in []string) string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		h := http.CanonicalHeaderKey(strings.TrimSpace(raw))
		if h == "" {
			continue
		}
		key := strings.ToLower(h)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, h)
	}
	return strings.Join(out, ", ")
}

// addVary добавляет значение в Vary, не создавая дублей.
func addVary(h http.Header, value string) {
	for _, line := range h.Values("Vary") {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}

type moduleKey struct{}

// Module возвращает stateless-бандл CORS-модуля (секция flecta.cors и *CORS).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("cors")),
		flecta.Of(New),
	)
}

// Enable регистрирует CORS-модуль: секцию flecta.cors и компонент *CORS.
// Идемпотентен до вызова flecta.ResetRegistry; вызывается приложением после импорта пакета.
//
// Секция вынесена на верхний уровень (flecta.cors), а не в flecta.http.cors:
// strict-декодирование flecta.http не допускает незнакомых вложенных ключей.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
