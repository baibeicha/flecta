package config

import "strings"

// redactedValue — маркер маскировки в Dump/Props.Dump.
const redactedValue = "[REDACTED]"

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
