package auth

import (
	"strings"

	"github.com/baibeicha/flecta/web"
)

type accessRule struct {
	permitAll     bool
	authenticated bool
	any           bool
	authorities   []string
}

// Rule — правило доступа Spring-стиля.
type Rule struct {
	pattern string
	anyPath bool
	action  accessRule
}

// RuleBuilder — построитель правила.
type RuleBuilder struct {
	pattern string
	anyPath bool
}

// Match создаёт правило для шаблона пути (`*` — сегмент, `**` — хвост).
// Шаблон без wildcard'ов покрывает и подпути: Match("/admin") эквивалентен
// Match("/admin/**"), а Match("/") — всем путям (A-05).
func Match(pattern string) RuleBuilder { return RuleBuilder{pattern: pattern} }

// AnyRequest — правило для любого пути.
func AnyRequest() RuleBuilder { return RuleBuilder{anyPath: true} }

// PermitAll разрешает всем.
func (b RuleBuilder) PermitAll() Rule {
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{permitAll: true}}
}

// Authenticated требует любой аутентификации.
func (b RuleBuilder) Authenticated() Rule {
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{authenticated: true}}
}

// HasAuthority требует право.
func (b RuleBuilder) HasAuthority(authority string) Rule {
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{authorities: []string{authority}}}
}

// HasAnyAuthority требует любое из прав.
func (b RuleBuilder) HasAnyAuthority(authorities ...string) Rule {
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{any: true, authorities: authorities}}
}

// HasRole требует роль.
func (b RuleBuilder) HasRole(role string) Rule {
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{authorities: []string{"role:" + role}}}
}

// HasAnyRole требует любую из ролей.
func (b RuleBuilder) HasAnyRole(roles ...string) Rule {
	authorities := make([]string, 0, len(roles))
	for _, r := range roles {
		authorities = append(authorities, "role:"+r)
	}
	return Rule{pattern: b.pattern, anyPath: b.anyPath, action: accessRule{any: true, authorities: authorities}}
}

// matches сообщает, применимо ли правило к пути. Шаблон без wildcard'ов
// трактуется как префикс: Match("/admin") покрывает и /admin, и /admin/users
// (A-05). Шаблон с `*`/`**` использует обычную сегментную семантику.
func (r Rule) matches(path string) bool {
	if r.anyPath {
		return true
	}
	return matchPath(r.matchPattern(), path)
}

// matchPattern возвращает шаблон для сопоставления: если в шаблоне нет
// wildcard'ов, к нему добавляется `/**`, чтобы правило не «молчало» на
// подпутях.
func (r Rule) matchPattern() string {
	if strings.Contains(r.pattern, "*") {
		return r.pattern
	}
	base := strings.TrimRight(r.pattern, "/")
	if base == "" {
		return "/**"
	}
	return base + "/**"
}

func matchPath(pattern, path string) bool {
	pp := splitSegments(pattern)
	ss := splitSegments(path)

	i := 0
	for ; i < len(pp); i++ {
		if pp[i] == "**" {
			return true
		}
		if i >= len(ss) {
			return false
		}
		if pp[i] == "*" {
			continue
		}
		if pp[i] != ss[i] {
			return false
		}
	}
	return i == len(ss)
}

func splitSegments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func (r Rule) check(az *authorization) error {
	if r.action.permitAll {
		return nil
	}
	if az == nil || !az.Authenticated() {
		return web.Unauthorized("authentication required")
	}
	if r.action.authenticated {
		return nil
	}
	for _, want := range r.action.authorities {
		if az.Has(want) {
			return nil
		}
	}
	return web.Forbidden("insufficient authority")
}
