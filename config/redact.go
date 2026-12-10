package config

import (
	"net/http"
	"strings"
)

// RedactedValue is the replacement marker used when redacting secrets.
const RedactedValue = "[REDACTED]"

// redactedValue — маркер маскировки в Dump/Props.Dump.
const redactedValue = RedactedValue

// dumpSecretMarkers — подстроки имени ключа, значение которого маскируется
// целиком при дампе конфига. Кроме явного типа Secret это ловит обычные
// string-поля вроде db.dsn, broker.password, token, api_key.
var dumpSecretMarkers = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"authorization",
	"cookie",
}

// dumpURLKeys — ключи-URL: значение маскируется целиком (в отличие от логов,
// где у URL скрывается только userinfo: дамп конфига не должен содержать ни
// query-параметров с токенами, ни внутренних адресов).
var dumpURLKeys = map[string]bool{
	"dsn": true,
	"url": true,
	"uri": true,
}

// headerSecretMarkers — имена HTTP-заголовков, значения которых маскируются
// внутри секции headers.
var headerSecretMarkers = []string{
	"authorization",
	"proxyauthorization",
	"cookie",
	"setcookie",
	"apikey",
	"token",
	"secret",
	"password",
	"credential",
}

// normalizeConfigKey приводит имя ключа к нижнему регистру без '_', '-' и '.'.
func normalizeConfigKey(key string) string {
	replacer := strings.NewReplacer("_", "", "-", "", ".", "")
	return replacer.Replace(strings.ToLower(strings.TrimSpace(key)))
}

// dumpSecretKey сообщает, что значение по этому пути маскируется целиком.
func dumpSecretKey(key string) bool {
	k := normalizeConfigKey(key)
	if k == "" {
		return false
	}
	if dumpURLKeys[k] {
		return true
	}
	for _, marker := range dumpSecretMarkers {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// headersKey сообщает, что ключ — секция HTTP-заголовков: у неё маскируются
// значения только секретных заголовков, остальные остаются для диагностики.
func headersKey(key string) bool {
	k := normalizeConfigKey(key)
	return k == "headers" || k == "header"
}

// secretHeader сообщает, что заголовок с таким именем содержит учётные данные.
func secretHeader(name string) bool {
	k := normalizeConfigKey(name)
	if k == "" {
		return false
	}
	for _, marker := range headerSecretMarkers {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// IsSecretHeader reports whether an HTTP header name is considered sensitive
// and should have its value redacted in logs, dumps, and recordings.
func IsSecretHeader(name string) bool {
	return secretHeader(name)
}

// RedactSecrets replaces any non-empty secret substring in s with RedactedValue.
func RedactSecrets(s string, secrets ...string) string {
	if s == "" || len(secrets) == 0 {
		return s
	}
	out := s
	for _, sec := range secrets {
		if sec != "" {
			out = strings.ReplaceAll(out, sec, RedactedValue)
		}
	}
	return out
}

// RedactHeaders returns a cloned copy of h where sensitive headers (per
// IsSecretHeader) and any values containing known secrets are replaced with
// RedactedValue.
func RedactHeaders(h http.Header, secrets ...string) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vals := range h {
		if secretHeader(k) {
			out[k] = []string{RedactedValue}
			continue
		}
		cloned := make([]string, len(vals))
		for i, v := range vals {
			cloned[i] = RedactSecrets(v, secrets...)
		}
		out[k] = cloned
	}
	return out
}
