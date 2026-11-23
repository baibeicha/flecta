package httpc

import (
	"net/url"
	"strings"
)

// redactedURLMarker — замена скрытых компонентов URL в логах. Формат
// намеренно совпадает с redactedSnippet ("***"), чтобы редакция в логах была
// единообразной.
const redactedURLMarker = "***"

// sensitiveQueryKeys — query-параметры, значения которых не должны попадать в
// логи: bearer-токены, API-ключи, подписи и пароли. Сравнение регистро- и
// разделитель-независимое (api-key == api_key == ApiKey).
var sensitiveQueryKeys = map[string]struct{}{
	"token":        {},
	"access_token": {},
	"api_key":      {},
	"apikey":       {},
	"key":          {},
	"secret":       {},
	"password":     {},
	"signature":    {},
	"sig":          {},
}

// redactedURL возвращает URL для debug-логов: userinfo (user:password@) и
// значения чувствительных query-параметров заменяются на ***. Остальные
// параметры, путь и fragment сохраняются — по логу должно быть видно, куда
// ушёл запрос, но не с какими секретами.
//
// URL не изменяется: редактируется копия, поэтому вызывающая сторона может
// дальше использовать исходный *url.URL.
func redactedURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	if cp.User != nil {
		// Маскируем весь userinfo: имя пользователя тоже может быть токеном
		// (https://token@host), а пароль — секретом.
		cp.User = url.User(redactedURLMarker)
	}
	if cp.RawQuery != "" {
		query := cp.Query()
		for key := range query {
			if sensitiveQueryKey(key) {
				query[key] = []string{redactedURLMarker}
			}
		}
		cp.RawQuery = query.Encode()
	}
	// url.URL.String экранирует "*" в userinfo и query как %2A: в логе это
	// выглядит как %2A%2A%2A. Возвращаем маркер к читаемому виду; на
	// безопасность это не влияет — скрытые значения всё равно не печатаются.
	return strings.ReplaceAll(cp.String(), "%2A", "*")
}

// sensitiveQueryKey сообщает, что значение query-ключа нужно маскировать.
func sensitiveQueryKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	_, ok := sensitiveQueryKeys[k]
	return ok
}
