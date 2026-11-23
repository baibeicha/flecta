package grpc

import (
	"context"

	"github.com/baibeicha/flecta/auth"
	flectalog "github.com/baibeicha/flecta/log"
	"github.com/baibeicha/flecta/web"
	"google.golang.org/grpc/metadata"
)

type requestIDCtxKey struct{}

// WithRequestID кладёт идентификатор запроса в контекст. Идентификатор
// становится доступен grpc.RequestIDFrom, web.RequestIDFrom и log.ID, а
// клиентский интерсептор Manager'а переносит его в metadata x-request-id.
func WithRequestID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(ctx, requestIDCtxKey{}, id)
	ctx = web.WithRequestID(ctx, id)
	return flectalog.WithID(ctx, id)
}

// RequestIDFrom возвращает идентификатор запроса из контекста. Проверяются
// собственное значение (WithRequestID), входящая и исходящая metadata
// gRPC, затем web-контекст и log-контекст. В серверном интерсепторе
// request-id значение уже разложено по всем этим местам.
func RequestIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(requestIDCtxKey{}).(string); ok && id != "" {
		return id
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if id := firstMetadata(md, requestIDKey); id != "" {
			return id
		}
	}
	if md, ok := metadata.FromOutgoingContext(ctx); ok {
		if id := firstMetadata(md, requestIDKey); id != "" {
			return id
		}
	}
	if id := web.RequestIDFrom(ctx); id != "" {
		return id
	}
	return flectalog.ID(ctx)
}

// PrincipalFrom возвращает аутентифицированного субъекта, установленного
// auth-интерсептором. Работает и для компонентов, которые читают
// web.PrincipalFrom: *auth.Principal реализует web.Principal.
func PrincipalFrom(ctx context.Context) (*auth.Principal, bool) {
	if ctx == nil {
		return nil, false
	}
	if p, ok := web.PrincipalFrom(ctx); ok {
		if ap, ok := p.(*auth.Principal); ok {
			return ap, true
		}
	}
	return nil, false
}

// firstMetadata возвращает первое непустое значение ключа.
func firstMetadata(md metadata.MD, key string) string {
	for _, v := range md.Get(key) {
		if v != "" {
			return v
		}
	}
	return ""
}
