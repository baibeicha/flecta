package oidc

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// defaultAccessTokenTypes — значения claim typ (и token_use), которые
// обозначают access-токен: Keycloak (Bearer), RFC 9068 (at+jwt), а также
// распространённые access_token/access.
var defaultAccessTokenTypes = []string{"bearer", "at+jwt", "access_token", "access"}

// claimMap — generic claims.
type claimMap map[string]any

// getPath достаёт значение по dot-пути (roles_claim вида realm_access.roles).
func (c claimMap) getPath(path string) any {
	if path == "" {
		return nil
	}
	var cur any = map[string]any(c)
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[part]
		if !ok {
			return nil
		}
	}
	return cur
}

// stringsOf приводит значение к срезу строк (строка, []string, []any).
func stringsOf(v any) []string {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return strings.Fields(x)
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// number приводит JSON-число к int64.
func number(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

// audienceMatches проверяет aud (строка или массив).
//
// Пустое ожидание не совпадает ни с чем: для resource server audience
// обязателен (проверяется в NewProvider/NewService), поэтому сюда пустое
// значение попадать не должно. Возврат false для пустого ожидания — защита в
// глубину: без него валидно подписанный токен любого клиента IdP считался бы
// своим.
func audienceMatches(v any, want string) bool {
	if want == "" {
		return false
	}
	for _, aud := range stringsOf(v) {
		if aud == want {
			return true
		}
	}
	return false
}

// rolesFromClaims извлекает роли по пути.
func rolesFromClaims(c claimMap, path string) []string {
	return stringsOf(c.getPath(path))
}

// scopesFromClaims извлекает scopes (строка с пробелами или массив).
func scopesFromClaims(c claimMap, claim string) []string {
	return stringsOf(c.getPath(claim))
}

// expiryFromClaims возвращает exp и проверяет сроки.
func expiryFromClaims(c claimMap, now time.Time) (time.Time, error) {
	var exp time.Time
	if v, ok := c["exp"]; ok {
		exp = time.Unix(number(v), 0)
		if !exp.IsZero() && now.After(exp) {
			return exp, errors.New("token is expired")
		}
	}
	if v, ok := c["nbf"]; ok {
		nbf := time.Unix(number(v), 0)
		if !nbf.IsZero() && now.Before(nbf) {
			return exp, errors.New("token is not valid yet")
		}
	}
	return exp, nil
}

// normalizeTokenTypes приводит список допустимых типов токена к нижнему
// регистру и убирает пустые значения.
func normalizeTokenTypes(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || slices.Contains(out, v) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// tokenTypeError проверяет, что claims описывают access-токен, а не ID- или
// refresh-токен того же провайдера (token confusion).
//
// Проверка fail-closed: если claim typ или token_use присутствует, его значение
// обязано быть в списке допустимых (по умолчанию Bearer для Keycloak, at+jwt
// для RFC 9068, access_token/access). Keycloak помечает ID-токены typ=ID,
// Cognito — token_use=id; такие токены отклоняются, даже если aud совпал.
//
// azp (authorized party) при наличии сверяется с client_id: токен, выпущенный
// другому клиенту, ресурсным сервером не принимается. Если client_id не задан,
// сверять azp не с чем — проверка пропускается.
func tokenTypeError(c claimMap, allowed []string, clientID string) error {
	if len(allowed) == 0 {
		allowed = defaultAccessTokenTypes
	}
	for _, name := range []string{"typ", "token_use"} {
		raw, ok := c[name]
		if !ok {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s claim is not a string", name)
		}
		if !slices.Contains(allowed, strings.ToLower(strings.TrimSpace(value))) {
			return fmt.Errorf("%s=%q is not an access token type", name, value)
		}
	}

	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return nil
	}
	raw, ok := c["azp"]
	if !ok {
		return nil
	}
	azp, ok := raw.(string)
	if !ok || azp == "" {
		return errors.New("azp claim is invalid")
	}
	if subtle.ConstantTimeCompare([]byte(azp), []byte(clientID)) != 1 {
		return errors.New("azp does not match client_id")
	}
	return nil
}
