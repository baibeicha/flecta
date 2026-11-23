package grpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/baibeicha/flecta/resilience"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Manager — пул именованных gRPC-подключений из Section.Clients.
//
// Подключения создаются лениво и кэшируются: повторный Dial с тем же именем
// возвращает тот же *grpc.ClientConn. Транспорт: TLS по умолчанию (системные
// корни или ClientConfig.TLS), plaintext — только при ClientConfig.Insecure
// (или TLS.Insecure) вместе с AllowPlaintext=true. Клиентские интерсепторы:
//
//   - метрики (Observer) — длительность и код каждого вызова;
//   - request-id — переносит x-request-id из контекста/входящей metadata;
//   - token — добавляет authorization: Bearer из SetTokenSource;
//   - timeout — ограничивает unary-вызов целиком;
//   - retry — повторяет unary на Unavailable/DeadlineExceeded через
//     resilience.Policy, если Retries > 0.
type Manager struct {
	cfg Section

	mu        sync.Mutex
	conns     map[string]*grpc.ClientConn
	closed    bool
	closeErr  error
	closeDone chan struct{}

	tokenMu     sync.RWMutex
	tokenSource func(context.Context) string
}

// NewManager создаёт менеджер по секции flecta.grpc. Секция обязательна;
// клиенты без addr или с пустым именем дают ErrInvalidConfig. Пустой список
// клиентов допустим — Dial вернёт ErrUnknownClient/ErrNoDefaultClient.
func NewManager(cfg *Section) (*Manager, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}
	clients, err := normalizeClients(cfg.Clients)
	if err != nil {
		return nil, err
	}
	s := *cfg
	s.Clients = clients
	return &Manager{
		cfg:       s,
		conns:     make(map[string]*grpc.ClientConn),
		closeDone: make(chan struct{}),
	}, nil
}

// SetTokenSource задаёт источник Bearer-токена для исходящих вызовов.
// Функция вызывается на каждый unary/stream вызов; пустая строка означает
// "без токена". nil отключает добавление authorization. Уже установленный
// вызывающей стороной заголовок authorization не перезаписывается.
func (m *Manager) SetTokenSource(fn func(ctx context.Context) string) {
	m.tokenMu.Lock()
	defer m.tokenMu.Unlock()
	m.tokenSource = fn
}

func (m *Manager) token(ctx context.Context) string {
	m.tokenMu.RLock()
	fn := m.tokenSource
	m.tokenMu.RUnlock()
	if fn == nil {
		return ""
	}
	return fn(ctx)
}

// Dial возвращает подключение к именованному клиенту. Пустое имя означает
// Default. Подключение создаётся лениво (grpc.NewClient) и кэшируется.
func (m *Manager) Dial(name string) (*grpc.ClientConn, error) {
	if m == nil {
		return nil, ErrManagerClosed
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrManagerClosed
	}

	name, cfg, err := m.pick(name)
	if err != nil {
		return nil, err
	}
	if cc, ok := m.conns[name]; ok {
		return cc, nil
	}
	opts, err := m.dialOptions(cfg)
	if err != nil {
		return nil, fmt.Errorf("grpc: dial %q (%s): %w", name, cfg.Addr, err)
	}
	cc, err := grpc.NewClient(cfg.Addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("grpc: dial %q (%s): %w", name, cfg.Addr, err)
	}
	m.conns[name] = cc
	return cc, nil
}

// Default возвращает клиента "default"; если его нет, но в конфиге ровно
// один клиент — этого клиента. Иначе ErrNoDefaultClient.
func (m *Manager) Default() (*grpc.ClientConn, error) { return m.Dial("") }

// pick выбирает клиента по имени. Вызывается под m.mu.
func (m *Manager) pick(name string) (string, ClientConfig, error) {
	if name != "" {
		c, ok := m.cfg.Clients[name]
		if !ok {
			return "", ClientConfig{}, fmt.Errorf("%w: %q", ErrUnknownClient, name)
		}
		return name, c, nil
	}
	if c, ok := m.cfg.Clients["default"]; ok {
		return "default", c, nil
	}
	if len(m.cfg.Clients) == 1 {
		for n, c := range m.cfg.Clients {
			return n, c, nil
		}
	}
	return "", ClientConfig{}, ErrNoDefaultClient
}

// dialOptions собирает транспорт и клиентские интерсепторы для клиента.
//
// Plaintext выбирается при Insecure или TLS.Insecure (это уже проверено
// normalizeClients: без allow_plaintext сюда не дойдёт). Иначе — TLS:
// TLS=nil даёт системные корневые сертификаты, TLS-секция добавляет
// CAFile/ServerName/клиентский сертификат. Ошибки чтения файлов возвращаются
// из Dial.
func (m *Manager) dialOptions(cfg ClientConfig) ([]grpc.DialOption, error) {
	creds := credentials.TransportCredentials(insecure.NewCredentials())
	if !cfg.Insecure && (cfg.TLS == nil || !cfg.TLS.Insecure) {
		tlsConf, err := clientTLSConfig(cfg.TLS)
		if err != nil {
			return nil, err
		}
		creds = credentials.NewTLS(tlsConf)
	}
	return []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(m.unaryClientInterceptors(cfg)...),
		grpc.WithChainStreamInterceptor(m.streamClientInterceptors()...),
	}, nil
}

// unaryClientInterceptors: timeout → metrics → retry → request-id → token.
// Метрики снаружи retry, поэтому событие одно на логический вызов, а
// длительность включает все попытки.
func (m *Manager) unaryClientInterceptors(cfg ClientConfig) []grpc.UnaryClientInterceptor {
	out := make([]grpc.UnaryClientInterceptor, 0, 5)
	if cfg.Timeout > 0 {
		out = append(out, timeoutUnaryClient(cfg.Timeout))
	}
	out = append(out, metricsUnaryClient())
	if cfg.Retries > 0 {
		out = append(out, retryUnaryClient(cfg.Retries))
	}
	out = append(out, requestIDUnaryClient(), tokenUnaryClient(m))
	return out
}

// streamClientInterceptors: метрики → request-id → token. Retry и timeout
// применяются только к unary: повторять поток и ограничивать его целиком
// клиентский интерсептор не может без потери семантики.
func (m *Manager) streamClientInterceptors() []grpc.StreamClientInterceptor {
	return []grpc.StreamClientInterceptor{
		metricsStreamClient(),
		requestIDStreamClient(),
		tokenStreamClient(m),
	}
}

// Close закрывает все подключения. Идемпотентен.
func (m *Manager) Close() error { return m.Shutdown(context.Background()) }

// Shutdown закрывает все подключения; ctx принимается для совместимости с
// lifecycle DI (закрытие ClientConn не поддерживает отмену).
func (m *Manager) Shutdown(ctx context.Context) error {
	_ = ctx
	if m == nil {
		return nil
	}

	m.mu.Lock()
	if m.closed {
		done := m.closeDone
		m.mu.Unlock()
		<-done
		m.mu.Lock()
		err := m.closeErr
		m.mu.Unlock()
		return err
	}
	m.closed = true
	conns := m.conns
	m.conns = nil
	m.mu.Unlock()

	names := make([]string, 0, len(conns))
	for name := range conns {
		names = append(names, name)
	}
	sort.Strings(names)

	var errs []error
	for _, name := range names {
		if err := conns[name].Close(); err != nil {
			errs = append(errs, fmt.Errorf("grpc: close client %q: %w", name, err))
		}
	}
	err := errors.Join(errs...)

	m.mu.Lock()
	m.closeErr = err
	close(m.closeDone)
	m.mu.Unlock()
	return err
}

// ─── клиентские интерсепторы ──────────────────────────────────────────────

// timeoutUnaryClient ограничивает логический unary-вызов (включая повторы).
func timeoutUnaryClient(d time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		callCtx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return invoker(callCtx, method, req, reply, cc, opts...)
	}
}

// metricsUnaryClient отправляет событие о завершённом вызове.
func metricsUnaryClient() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		start := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)
		notify(ctx, Event{
			Method:   method,
			Code:     status.Code(err),
			Duration: time.Since(start),
			Err:      err,
		})
		return err
	}
}

// metricsStreamClient отправляет событие, когда поток завершился (RecvMsg
// вернул io.EOF/ошибку либо SendMsg/CloseSend завершились ошибкой).
func metricsStreamClient() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		start := time.Now()
		cs, err := streamer(ctx, desc, cc, method, opts...)
		if err != nil {
			notify(ctx, Event{
				Method:   method,
				Code:     status.Code(err),
				Duration: time.Since(start),
				Err:      err,
			})
			return nil, err
		}
		return &observedClientStream{
			ClientStream: cs,
			ctx:          ctx,
			method:       method,
			start:        start,
		}, nil
	}
}

// observedClientStream фиксирует завершение клиентского потока один раз.
type observedClientStream struct {
	grpc.ClientStream
	ctx    context.Context
	method string
	start  time.Time
	once   sync.Once
}

func (s *observedClientStream) finish(err error) {
	s.once.Do(func() {
		code := status.Code(err)
		evErr := err
		if errors.Is(err, io.EOF) {
			code = codes.OK
			evErr = nil
		}
		notify(s.ctx, Event{
			Method:   s.method,
			Code:     code,
			Duration: time.Since(s.start),
			Err:      evErr,
		})
	})
}

func (s *observedClientStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err != nil {
		s.finish(err)
	}
	return err
}

func (s *observedClientStream) SendMsg(m any) error {
	err := s.ClientStream.SendMsg(m)
	if err != nil {
		s.finish(err)
	}
	return err
}

func (s *observedClientStream) CloseSend() error {
	err := s.ClientStream.CloseSend()
	if err != nil {
		s.finish(err)
	}
	return err
}

// retryUnaryClient повторяет вызов на Unavailable/DeadlineExceeded через
// resilience.Policy. Неретраибельные ошибки оборачиваются в Permanent, чтобы
// политика остановилась, и разворачиваются обратно.
func retryUnaryClient(retries int) grpc.UnaryClientInterceptor {
	policy := resilience.New(
		resilience.Retry(retries, resilience.Exponential(50*time.Millisecond, 2*time.Second)),
	)
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := policy.Do(ctx, func(callCtx context.Context) error {
			callErr := invoker(callCtx, method, req, reply, cc, opts...)
			if callErr == nil {
				return nil
			}
			if !retryable(callErr) {
				return resilience.Permanent(callErr)
			}
			return callErr
		})

		var permanent *resilience.PermanentError
		if errors.As(err, &permanent) {
			return permanent.Err
		}
		// Policy возвращает ctx.Err() при исчерпании общего дедлайна —
		// приводим его к gRPC-статусу, ожидаемому вызывающей стороной.
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return status.Error(codes.DeadlineExceeded, context.DeadlineExceeded.Error())
		case errors.Is(err, context.Canceled):
			return status.Error(codes.Canceled, context.Canceled.Error())
		}
		return err
	}
}

func retryable(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	}
	return false
}

// requestIDUnaryClient переносит x-request-id из контекста/входящей metadata
// в исходящую metadata, если вызывающая сторона не задала его сама.
func requestIDUnaryClient() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(withRequestIDMetadata(ctx), method, req, reply, cc, opts...)
	}
}

func requestIDStreamClient() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(withRequestIDMetadata(ctx), desc, cc, method, opts...)
	}
}

func withRequestIDMetadata(ctx context.Context) context.Context {
	if md, ok := metadata.FromOutgoingContext(ctx); ok && len(md.Get(requestIDKey)) > 0 {
		return ctx
	}
	id := RequestIDFrom(ctx)
	if id == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, requestIDKey, id)
}

// tokenUnaryClient добавляет authorization: Bearer из SetTokenSource.
func tokenUnaryClient(m *Manager) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(withTokenMetadata(ctx, m.token(ctx)), method, req, reply, cc, opts...)
	}
}

func tokenStreamClient(m *Manager) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(withTokenMetadata(ctx, m.token(ctx)), desc, cc, method, opts...)
	}
}

func withTokenMetadata(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}
	if md, ok := metadata.FromOutgoingContext(ctx); ok && len(md.Get(authorizationKey)) > 0 {
		return ctx
	}
	if len(token) < 7 || !equalFoldASCII(token[:7], "bearer ") {
		token = "Bearer " + token
	}
	return metadata.AppendToOutgoingContext(ctx, authorizationKey, token)
}

// equalFoldASCII сравнивает префикс с "bearer " без allocation.
func equalFoldASCII(s, prefix string) bool {
	if len(s) != len(prefix) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != prefix[i] {
			return false
		}
	}
	return true
}
