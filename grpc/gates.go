package grpc

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Разрешения (authorization) для gRPC — аналог web/gates.go. Встроенный
// auth-интерсептор только проверяет токен и публикует Principal; эти гейты
// проверяют роли/права/scopes и возвращают codes.Unauthenticated /
// codes.PermissionDenied.
//
// Гейты регистрируются как пользовательские интерсепторы и выполняются после
// встроенного auth (см. RegisterUnary/RegisterStream):
//
//	grpc.RegisterUnary("admin-only", grpc.HasRole("admin"))
//	grpc.RegisterStream("billing-read", grpc.HasScope("billing:read"))
//
// Формат authorities совпадает с auth.Principal.Authorities: роль — "role:<имя>",
// scope — "scope:<имя>", произвольное право — как есть.

// HasAuthority требует конкретное право.
func HasAuthority(authority string) UnaryInterceptor { return requireUnary(false, authority) }

// HasAnyAuthority требует любое из прав.
func HasAnyAuthority(authorities ...string) UnaryInterceptor {
	return requireUnary(true, authorities...)
}

// HasRole требует роль.
func HasRole(role string) UnaryInterceptor { return requireUnary(false, "role:"+role) }

// HasAnyRole требует любую из ролей.
func HasAnyRole(roles ...string) UnaryInterceptor {
	return requireUnary(true, withPrefix("role:", roles)...)
}

// HasScope требует scope.
func HasScope(scope string) UnaryInterceptor { return requireUnary(false, "scope:"+scope) }

// HasAnyScope требует любой из scopes.
func HasAnyScope(scopes ...string) UnaryInterceptor {
	return requireUnary(true, withPrefix("scope:", scopes)...)
}

// HasAuthorityStream — stream-вариант HasAuthority.
func HasAuthorityStream(authority string) StreamInterceptor { return requireStream(false, authority) }

// HasAnyAuthorityStream — stream-вариант HasAnyAuthority.
func HasAnyAuthorityStream(authorities ...string) StreamInterceptor {
	return requireStream(true, authorities...)
}

// HasRoleStream — stream-вариант HasRole.
func HasRoleStream(role string) StreamInterceptor { return requireStream(false, "role:"+role) }

// HasAnyRoleStream — stream-вариант HasAnyRole.
func HasAnyRoleStream(roles ...string) StreamInterceptor {
	return requireStream(true, withPrefix("role:", roles)...)
}

// HasScopeStream — stream-вариант HasScope.
func HasScopeStream(scope string) StreamInterceptor { return requireStream(false, "scope:"+scope) }

// HasAnyScopeStream — stream-вариант HasAnyScope.
func HasAnyScopeStream(scopes ...string) StreamInterceptor {
	return requireStream(true, withPrefix("scope:", scopes)...)
}

// Allowed сообщает, есть ли у текущего субъекта все указанные права. Удобно
// для проверки внутри обработчика, когда интерсептор слишком груб.
func Allowed(ctx context.Context, authorities ...string) bool {
	return authorityAllowed(ctx, false, authorities)
}

func requireUnary(anyOf bool, authorities ...string) UnaryInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := requireAuthority(ctx, anyOf, authorities); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func requireStream(anyOf bool, authorities ...string) StreamInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := requireAuthority(ss.Context(), anyOf, authorities); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// requireAuthority превращает отсутствие субъекта в Unauthenticated, а
// недостаток прав — в PermissionDenied, не раскрывая список прав клиенту.
func requireAuthority(ctx context.Context, anyOf bool, authorities []string) error {
	if p, ok := PrincipalFrom(ctx); !ok || p == nil {
		return status.Error(codes.Unauthenticated, "authentication required")
	}
	if !authorityAllowed(ctx, anyOf, authorities) {
		return status.Error(codes.PermissionDenied, "insufficient authority")
	}
	return nil
}

// authorityAllowed сверяет права субъекта из контекста с требуемыми. anyOf
// означает "достаточно одного", иначе нужны все.
func authorityAllowed(ctx context.Context, anyOf bool, authorities []string) bool {
	if len(authorities) == 0 {
		return true
	}
	p, ok := PrincipalFrom(ctx)
	if !ok || p == nil {
		return false
	}
	granted := p.Authorities()
	for _, want := range authorities {
		found := false
		for _, got := range granted {
			if got == want {
				found = true
				break
			}
		}
		if anyOf && found {
			return true
		}
		if !anyOf && !found {
			return false
		}
	}
	return !anyOf
}

// withPrefix добавляет префикс к каждому элементу (роль/scope).
func withPrefix(prefix string, values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, prefix+v)
	}
	return out
}
