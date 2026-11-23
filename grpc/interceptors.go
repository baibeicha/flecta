package grpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// UnaryInterceptor — серверный unary-интерсептор.
type UnaryInterceptor = grpc.UnaryServerInterceptor

// StreamInterceptor — серверный stream-интерсептор.
type StreamInterceptor = grpc.StreamServerInterceptor

type namedUnary struct {
	id string
	fn UnaryInterceptor
}

type namedStream struct {
	id string
	fn StreamInterceptor
}

var (
	interceptorsMu sync.RWMutex
	unaryExtra     []namedUnary
	streamExtra    []namedStream
)

// RegisterUnary регистрирует дополнительный серверный unary-интерсептор.
// Пользовательские интерсепторы выполняются после встроенных (recover,
// request-id, access-log, metrics, auth) в порядке регистрации — то есть
// видят уже заполненный контекст (request-id, principal) и могут вернуть
// на него ошибку. Регистрация глобальна для всех серверов; вызывайте её до
// сборки приложения. Пустой id или nil игнорируются.
func RegisterUnary(id string, fn UnaryInterceptor) {
	if id == "" || fn == nil {
		return
	}
	interceptorsMu.Lock()
	defer interceptorsMu.Unlock()
	unaryExtra = append(unaryExtra, namedUnary{id: id, fn: fn})
}

// RegisterStream регистрирует дополнительный серверный stream-интерсептор.
// Действуют те же правила порядка и области видимости, что и у RegisterUnary.
func RegisterStream(id string, fn StreamInterceptor) {
	if id == "" || fn == nil {
		return
	}
	interceptorsMu.Lock()
	defer interceptorsMu.Unlock()
	streamExtra = append(streamExtra, namedStream{id: id, fn: fn})
}

// ResetInterceptors очищает реестр пользовательских интерсепторов (для тестов).
func ResetInterceptors() {
	interceptorsMu.Lock()
	defer interceptorsMu.Unlock()
	unaryExtra = nil
	streamExtra = nil
}

func unarySnapshot() []UnaryInterceptor {
	interceptorsMu.RLock()
	defer interceptorsMu.RUnlock()
	out := make([]UnaryInterceptor, len(unaryExtra))
	for i, v := range unaryExtra {
		out[i] = v.fn
	}
	return out
}

func streamSnapshot() []StreamInterceptor {
	interceptorsMu.RLock()
	defer interceptorsMu.RUnlock()
	out := make([]StreamInterceptor, len(streamExtra))
	for i, v := range streamExtra {
		out[i] = v.fn
	}
	return out
}

// unaryServerInterceptors собирает цепочку: recover → request-id →
// access-log → metrics → auth → пользовательские.
func (s *Server) unaryServerInterceptors() []grpc.UnaryServerInterceptor {
	chain := []grpc.UnaryServerInterceptor{
		recoverUnary(s.log),
		requestIDUnary(),
		accessLogUnary(s.log),
		metricsUnaryServer(),
	}
	if s.verifier != nil {
		chain = append(chain, authUnary(s.container, s.verifier, s.log))
	}
	return append(chain, unarySnapshot()...)
}

// streamServerInterceptors повторяет порядок unary-цепочки.
func (s *Server) streamServerInterceptors() []grpc.StreamServerInterceptor {
	chain := []grpc.StreamServerInterceptor{
		recoverStream(s.log),
		requestIDStream(),
		accessLogStream(s.log),
		metricsStreamServer(),
	}
	if s.verifier != nil {
		chain = append(chain, authStream(s.container, s.verifier, s.log))
	}
	return append(chain, streamSnapshot()...)
}

// recoverUnary превращает панику обработчика в codes.Internal и пишет стек
// в лог. Стоит первым, поэтому ловит панику на любом уровне цепочки.
func recoverUnary(l *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if p := recover(); p != nil {
				l.Error("grpc: panic",
					"method", info.FullMethod,
					"err", p,
					"request_id", RequestIDFrom(ctx),
					"stack", string(debug.Stack()),
				)
				resp = nil
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

// recoverStream — stream-аналог recoverUnary.
func recoverStream(l *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if p := recover(); p != nil {
				l.Error("grpc: panic",
					"method", info.FullMethod,
					"err", p,
					"request_id", RequestIDFrom(ss.Context()),
					"stack", string(debug.Stack()),
				)
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(srv, ss)
	}
}

// requestIDUnary читает x-request-id из входящей metadata (или генерирует
// uuid), кладёт его в контекст и возвращает в заголовках ответа.
func requestIDUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		id := incomingRequestID(ctx)
		if id == "" {
			id = uuid.New().String()
		}
		ctx = WithRequestID(ctx, id)
		_ = grpc.SetHeader(ctx, metadata.Pairs(requestIDKey, id))
		return handler(ctx, req)
	}
}

// requestIDStream — stream-аналог requestIDUnary.
func requestIDStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		id := incomingRequestID(ss.Context())
		if id == "" {
			id = uuid.New().String()
		}
		ctx := WithRequestID(ss.Context(), id)
		_ = ss.SetHeader(metadata.Pairs(requestIDKey, id))
		return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: ctx})
	}
}

// accessLogUnary логирует каждый unary-вызов: метод, код, длительность.
func accessLogUnary(l *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				l.Info("grpc",
					"method", info.FullMethod,
					"code", codes.Internal.String(),
					"duration", time.Since(start),
					"request_id", RequestIDFrom(ctx),
				)
				panic(p)
			}
			l.Info("grpc",
				"method", info.FullMethod,
				"code", status.Code(err).String(),
				"duration", time.Since(start),
				"request_id", RequestIDFrom(ctx),
			)
		}()
		return handler(ctx, req)
	}
}

// accessLogStream — stream-аналог accessLogUnary.
func accessLogStream(l *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				l.Info("grpc",
					"method", info.FullMethod,
					"code", codes.Internal.String(),
					"duration", time.Since(start),
					"request_id", RequestIDFrom(ss.Context()),
				)
				panic(p)
			}
			l.Info("grpc",
				"method", info.FullMethod,
				"code", status.Code(err).String(),
				"duration", time.Since(start),
				"request_id", RequestIDFrom(ss.Context()),
			)
		}()
		return handler(srv, ss)
	}
}

// metricsUnaryServer отправляет Observer'ам событие о каждом вызове; паника
// учитывается как codes.Internal и пробрасывается дальше к recover.
func metricsUnaryServer() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				notify(ctx, Event{
					Method:   info.FullMethod,
					Code:     codes.Internal,
					Duration: time.Since(start),
					Err:      fmt.Errorf("panic: %v", p),
				})
				panic(p)
			}
			notify(ctx, Event{
				Method:   info.FullMethod,
				Code:     status.Code(err),
				Duration: time.Since(start),
				Err:      err,
			})
		}()
		return handler(ctx, req)
	}
}

// metricsStreamServer — stream-аналог metricsUnaryServer.
func metricsStreamServer() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				notify(ss.Context(), Event{
					Method:   info.FullMethod,
					Code:     codes.Internal,
					Duration: time.Since(start),
					Err:      fmt.Errorf("panic: %v", p),
				})
				panic(p)
			}
			notify(ss.Context(), Event{
				Method:   info.FullMethod,
				Code:     status.Code(err),
				Duration: time.Since(start),
				Err:      err,
			})
		}()
		return handler(srv, ss)
	}
}

// authUnary проверяет Bearer-токен через verifier и публикует Principal.
//
// Если сервер собран из DI-контейнера, на время вызова создаётся scope
// (web.WithScope): это позволяет передать в WithVerifier сам auth.Verify и
// даёт auth.Set возможность заполнить scoped-Authorization. Без контейнера
// или без auth.Enable проверка всё равно выполняется, а ошибка auth.Set
// игнорируется — Principal доступен через grpc.PrincipalFrom и
// web.PrincipalFrom.
func authUnary(c *di.Container, verify Verifier, l *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		token := bearerToken(incomingMetadata(ctx))
		if token == "" {
			return nil, status.Error(codes.Unauthenticated, "missing bearer token")
		}
		ctx, closeScope := withAuthScope(ctx, c)
		defer closeScope()

		p, err := verify(ctx, token)
		if err != nil {
			l.Debug("grpc: token verification failed", "method", info.FullMethod, "err", err)
			return nil, authError(ctx, err)
		}
		if p == nil {
			return nil, status.Error(codes.Unauthenticated, "invalid token")
		}
		if err := auth.Set(ctx, p, token, p.Expires); err != nil {
			// Штатная ситуация: auth.Enable не подключён или у контекста нет
			// web-scope. Principal всё равно публикуется ниже.
			l.Debug("grpc: auth.Set skipped", "method", info.FullMethod, "err", err)
		}
		ctx = web.WithPrincipal(ctx, p)
		return handler(ctx, req)
	}
}

// authStream — stream-аналог authUnary.
func authStream(c *di.Container, verify Verifier, l *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		token := bearerToken(incomingMetadata(ss.Context()))
		if token == "" {
			return status.Error(codes.Unauthenticated, "missing bearer token")
		}
		ctx, closeScope := withAuthScope(ss.Context(), c)
		defer closeScope()

		p, err := verify(ctx, token)
		if err != nil {
			l.Debug("grpc: token verification failed", "method", info.FullMethod, "err", err)
			return authError(ctx, err)
		}
		if p == nil {
			return status.Error(codes.Unauthenticated, "invalid token")
		}
		if err := auth.Set(ctx, p, token, p.Expires); err != nil {
			l.Debug("grpc: auth.Set skipped", "method", info.FullMethod, "err", err)
		}
		ctx = web.WithPrincipal(ctx, p)
		return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: ctx})
	}
}

// withAuthScope создаёт scoped-контекст для auth.Verify/auth.Set. Если
// контейнера нет, возвращает исходный контекст и пустую функцию закрытия.
func withAuthScope(ctx context.Context, c *di.Container) (context.Context, func()) {
	if c == nil {
		return ctx, func() {}
	}
	sc := c.NewScope(ctx)
	base := context.WithoutCancel(ctx)
	return web.WithScope(ctx, sc), func() { _ = sc.Close(base) }
}

// authError сохраняет отмену/дедлайн контекста, остальные ошибки проверки
// превращает в Unauthenticated, не раскрывая деталей клиенту.
func authError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case ctx != nil && ctx.Err() != nil:
		return status.FromContextError(ctx.Err()).Err()
	}
	return status.Error(codes.Unauthenticated, "invalid token")
}

// bearerToken извлекает токен из значения authorization. Префикс Bearer
// обязателен (регистр не важен): значение без него — например, Basic или
// голый токен — не принимается, чтобы схема аутентификации не подменялась.
func bearerToken(md metadata.MD) string {
	v := strings.TrimSpace(firstMetadata(md, authorizationKey))
	const prefix = "bearer "
	if len(v) <= len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(v[len(prefix):])
}

// maxRequestIDLen — предел длины x-request-id из входящей metadata.
const maxRequestIDLen = 64

// validRequestID проверяет x-request-id: только [A-Za-z0-9._-] и не длиннее
// 64 символов. Невалидное значение не попадает в контекст, ответ и логи —
// сервер генерирует свой uuid (защита от log injection и подмены корреляции).
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func incomingMetadata(ctx context.Context) metadata.MD {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		return md
	}
	return metadata.MD{}
}

// incomingRequestID возвращает валидный x-request-id или пустую строку:
// невалидное значение считается отсутствующим.
func incomingRequestID(ctx context.Context) string {
	id := strings.TrimSpace(firstMetadata(incomingMetadata(ctx), requestIDKey))
	if !validRequestID(id) {
		return ""
	}
	return id
}

// wrappedServerStream подменяет контекст, сохраняя остальные методы
// исходного потока.
type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context возвращает контекст с request-id/principal/scope.
func (w *wrappedServerStream) Context() context.Context { return w.ctx }
