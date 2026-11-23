package httpc

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxErrorSnippet — сколько байт тела показывать в тексте ошибки.
const maxErrorSnippet = 200

// redactedSnippet — замена значения секретного поля в сниппете.
const redactedSnippet = "[REDACTED]"

// Error — HTTP-ответ с не-2xx статусом.
//
// Code берётся из заголовка X-Error-Code, иначе из JSON-поля code/error тела,
// иначе — из стандартного текста статуса.
//
// Тело ответа доступно в Body, но в Error() по умолчанию не попадает: тела
// чужих сервисов содержат токены, ПДн и внутренние детали, а ошибка обычно
// уходит в лог и в ответ приложения. Сниппет добавляется только при
// ClientConfig.Debug=true и после редакции секретных полей (token, password,
// secret, authorization, cookie и userinfo в URL).
type Error struct {
	Status int
	Code   string
	Body   []byte

	// snippet — отредактированный фрагмент тела для текста ошибки. Пусто,
	// если debug у клиента выключен.
	snippet string
}

// Error реализует error.
func (e *Error) Error() string {
	if e == nil {
		return "httpc: <nil> error"
	}
	var b strings.Builder
	b.WriteString("httpc: unexpected status ")
	b.WriteString(strconv.Itoa(e.Status))
	if e.Code != "" {
		b.WriteString(" (")
		b.WriteString(e.Code)
		b.WriteString(")")
	}
	if e.snippet != "" {
		b.WriteString(": ")
		b.WriteString(e.snippet)
	}
	return b.String()
}

// newHTTPError создаёт *Error из ответа и прочитанного тела. debug включает
// отредактированный сниппет тела в текст ошибки (Error.Error); сырое тело
// всегда остаётся в Body.
func newHTTPError(resp *http.Response, body []byte, debug bool) *Error {
	e := &Error{
		Status: resp.StatusCode,
		Code:   errorCode(resp, body),
		Body:   body,
	}
	if debug {
		e.snippet = redactSnippet(bodySnippet(body))
	}
	return e
}

// errorCode извлекает машинный код ошибки.
func errorCode(resp *http.Response, body []byte) string {
	if code := resp.Header.Get("X-Error-Code"); code != "" {
		return code
	}
	var payload map[string]any
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil {
		for _, key := range []string{"code", "error"} {
			switch value := payload[key].(type) {
			case string:
				if value != "" {
					return value
				}
			case float64:
				return strconv.FormatFloat(value, 'f', -1, 64)
			}
		}
	}
	if text := http.StatusText(resp.StatusCode); text != "" {
		return text
	}
	return strconv.Itoa(resp.StatusCode)
}

// bodySnippet укорачивает тело для текста ошибки.
func bodySnippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > maxErrorSnippet {
		s = s[:maxErrorSnippet]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
		s += "..."
	}
	return strings.ReplaceAll(s, "\n", " ")
}

var (
	// quotedSnippetRe — секретное поле с quoted-значением в JSON/URL-подобном
	// тексте: "token": "abc", password="abc".
	quotedSnippetRe = regexp.MustCompile(`(?i)(token|password|passwd|secret|api[_-]?key|authorization|cookie)(["']?\s*[:=]\s*)"[^"]*"`)

	// bareSnippetRe — секретное поле без кавычек: token=abc, api_key=abc.
	bareSnippetRe = regexp.MustCompile(`(?i)\b(token|password|passwd|secret|api[_-]?key|authorization|cookie)=([^&\s,;}]+)`)

	// bearerSnippetRe — голый Bearer-токен в любом месте тела.
	bearerSnippetRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)

	// userinfoSnippetRe — userinfo в URL: scheme://user:password@host.
	userinfoSnippetRe = regexp.MustCompile(`(://)[^/@\s]*@`)
)

// redactSnippet маскирует секретные значения в сниппете тела. Редакция
// эвристическая (по именам полей), но она лучше, чем сырое тело чужого
// сервиса в логах.
func redactSnippet(s string) string {
	if s == "" {
		return ""
	}
	s = quotedSnippetRe.ReplaceAllString(s, `${1}${2}"`+redactedSnippet+`"`)
	s = bareSnippetRe.ReplaceAllString(s, `${1}=`+redactedSnippet)
	s = bearerSnippetRe.ReplaceAllString(s, "Bearer "+redactedSnippet)
	s = userinfoSnippetRe.ReplaceAllString(s, `${1}`+redactedSnippet+`@`)
	return s
}

// compile-time проверка, что *Error реализует error.
var _ error = (*Error)(nil)
