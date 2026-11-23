package web

import (
	"context"
	"net/http"
)

// Principal — авторизованный субъект запроса.
type Principal interface {
	Authorities() []string
}

type principalKey struct{}

// WithPrincipal кладёт субъекта в контекст.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom достаёт субъекта из контекста.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok && p != nil
}

// HasAuthority требует конкретное право.
func HasAuthority(authority string) Middleware { return requireAuthority(false, authority) }

// HasAnyAuthority требует любое из прав.
func HasAnyAuthority(authorities ...string) Middleware { return requireAuthority(true, authorities...) }

// HasRole требует роль.
func HasRole(role string) Middleware { return requireAuthority(false, "role:"+role) }

// HasAnyRole требует любую из ролей.
func HasAnyRole(roles ...string) Middleware {
	authorities := make([]string, 0, len(roles))
	for _, r := range roles {
		authorities = append(authorities, "role:"+r)
	}
	return requireAuthority(true, authorities...)
}

// HasScope требует scope.
func HasScope(scope string) Middleware { return requireAuthority(false, "scope:"+scope) }

func requireAuthority(anyOf bool, authorities ...string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFrom(r.Context())
			if !ok {
				writeError(w, r, Unauthorized("authentication required"), nil)
				return
			}
			granted := p.Authorities()
			allowed := false
			for _, want := range authorities {
				for _, got := range granted {
					if got == want {
						allowed = true
						break
					}
				}
				if allowed && anyOf {
					break
				}
				if !allowed && !anyOf {
					break
				}
			}
			if !allowed {
				writeError(w, r, Forbidden("insufficient authority"), nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
