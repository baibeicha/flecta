package auth

import (
	"strings"
	"sync"
)

// Публичные пути, зарегистрированные модулями (например, OIDC
// front/back-channel logout). Это не конфиг приложения: пути объявляет сам
// модуль, который их и обслуживает, чтобы правила вида AnyRequest().Authenticated()
// не превращали endpoint'ы, вызываемые провайдером без пользовательской сессии,
// в 401.
var (
	publicPathsMu sync.RWMutex
	publicPaths   = map[string]struct{}{}
)

// AddPublicPath помечает пути публичными для middleware: запросы к ним не
// требуют аутентификации и не проверяются правилами (Rule).
//
// Путь сравнивается точно, как он приходит в r.URL.Path, поэтому модуль обязан
// передавать итоговый шаблон маршрута (с учётом base_path). Идемпотентен.
func AddPublicPath(paths ...string) {
	publicPathsMu.Lock()
	defer publicPathsMu.Unlock()
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || !strings.HasPrefix(p, "/") {
			continue
		}
		publicPaths[p] = struct{}{}
	}
}

// IsPublicPath сообщает, зарегистрирован ли путь как публичный.
func IsPublicPath(path string) bool {
	publicPathsMu.RLock()
	defer publicPathsMu.RUnlock()
	_, ok := publicPaths[path]
	return ok
}
