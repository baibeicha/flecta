package apikey

import (
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/web"
)

// MiddlewarePriority ставит проверку API-ключа до auth: principal должен
// быть заполнен, когда auth применяет правила и гейты.
func (a *Authenticator) MiddlewarePriority() int { return 6 }

// Middleware читает ключ из настроенного заголовка.
//
// Пустой заголовок — не ошибка: запрос передаётся дальше без аутентификации,
// и решение принимает auth. Невалидный ключ (битый формат, неизвестный id,
// неверный секрет, истёкший или отозванный ключ) отклоняется 401 с
// нейтральным сообщением. Значение заголовка нигде не логируется.
func (a *Authenticator) Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a == nil || a.store == nil || a.cfg == nil {
				next.ServeHTTP(w, r)
				return
			}

			raw := strings.TrimSpace(r.Header.Get(a.cfg.Header))
			if raw == "" {
				next.ServeHTTP(w, r)
				return
			}

			id, secret, ok := parseKey(raw)
			if !ok {
				web.WriteError(w, r, web.Unauthorized("invalid api key"))
				return
			}

			key, err := a.store.GetByID(r.Context(), id)
			if err != nil || key == nil || key.Revoked || expired(key.ExpiresAt, time.Now()) || !secretMatches(key.Hash, secret) {
				// Причина отказа не раскрывается: иначе по ответу можно
				// отличить существующий id от несуществующего.
				web.WriteError(w, r, web.Unauthorized("invalid api key"))
				return
			}

			subject := "apikey:" + id
			p := auth.NewPrincipal(subject).
				WithRoles(key.Roles...).
				WithScopes(key.Scopes...)
			p.Expires = key.ExpiresAt
			if err := auth.Set(r.Context(), p, subject, key.ExpiresAt); err != nil {
				// auth не подключён или scope недоступен: это ошибка сборки
				// приложения, а не клиента.
				web.WriteError(w, r, web.StatusError(http.StatusInternalServerError, "auth subsystem is not initialized"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// parseKey разбирает flk_<id>_<secret> (id должен быть непустым hex) и
// flk__<id>.<secret> (id и secret непустые). Секрет может содержать '_' или '.'
// из base64url, поэтому разделитель ищется только один раз.
func parseKey(v string) (id, secret string, ok bool) {
	if len(v) <= len(keyPrefix) || len(v) > maxKeyLen {
		return "", "", false
	}
	rest, found := strings.CutPrefix(v, keyPrefix)
	if !found {
		return "", "", false
	}
	if dotted, isDotted := strings.CutPrefix(rest, "_"); isDotted {
		id, secret, found = strings.Cut(dotted, ".")
		if !found || id == "" || secret == "" {
			return "", "", false
		}
		return id, secret, true
	}
	id, secret, found = strings.Cut(rest, "_")
	if !found || id == "" || secret == "" {
		return "", "", false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", "", false
	}
	return id, secret, true
}

// expired сообщает, истёк ли срок действия; zero — бессрочный ключ.
func expired(expiresAt, now time.Time) bool {
	return !expiresAt.IsZero() && !now.Before(expiresAt)
}

// subtleConstantTimeCompare сравнивает байтовые строки равной длины за
// постоянное время. Разные длины не сравниваются: хэш всегда 32 байта.
func subtleConstantTimeCompare(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}
