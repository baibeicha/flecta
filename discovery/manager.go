package discovery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Option настраивает Manager.
type Option func(*Manager)

// WithTTL задаёт время жизни закешированного ответа. <= 0 — DefaultTTL.
func WithTTL(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.ttl = d
		}
	}
}

// WithRefreshInterval задаёт период фонового обновления закешированных
// сервисов. <= 0 отключает фоновое обновление: данные обновляются только
// через Get после истечения TTL.
func WithRefreshInterval(d time.Duration) Option {
	return func(m *Manager) {
		m.interval = d
		m.intervalSet = true
	}
}

// WithTimeout ограничивает один вызов Resolver.Resolve. <= 0 отключает
// таймаут (по умолчанию DefaultTimeout).
func WithTimeout(d time.Duration) Option {
	return func(m *Manager) { m.timeout = d }
}

// WithErrorHandler задаёт обработчик ошибок обновления. Он вызывается и для
// фоновых обновлений, и для неудачных Get; при этом последнее успешное
// значение остаётся в кеше. Обработчик может вызываться из разных горутин,
// поэтому должен быть потокобезопасным. Не вызывайте из него Close: при
// фоновом обновлении обработчик выполняется в горутине, которую Close ждёт.
func WithErrorHandler(fn func(service string, err error)) Option {
	return func(m *Manager) { m.onError = fn }
}

type managerEntry struct {
	instances []Instance
	expires   time.Time
}

type managerCall struct {
	done      chan struct{}
	instances []Instance
	err       error
}

// Manager кеширует ответы Resolver и периодически их обновляет.
//
// Get возвращает свежие данные из кеша, при промахе — резолвит сервис.
// Если обновление завершилось ошибкой, а предыдущее успешное значение есть,
// Get возвращает его (stale-if-error) без ошибки. Фоновое обновление
// запускается при первом Get/Watch и останавливается Close.
type Manager struct {
	resolver Resolver

	ttl         time.Duration
	interval    time.Duration
	intervalSet bool
	timeout     time.Duration
	onError     func(service string, err error)
	now         func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	kick   chan struct{}

	mu      sync.Mutex
	entries map[string]*managerEntry
	calls   map[string]*managerCall
	watched map[string]struct{}
	started bool
	closed  bool
	done    chan struct{}
}

// NewManager создаёт менеджер поверх резолвера.
//
// По умолчанию TTL — DefaultTTL, таймаут одного Resolve — DefaultTimeout,
// период фонового обновления — половина TTL.
func NewManager(r Resolver, opts ...Option) *Manager {
	m := &Manager{
		resolver: r,
		ttl:      DefaultTTL,
		timeout:  DefaultTimeout,
		now:      time.Now,
		kick:     make(chan struct{}, 1),
		entries:  make(map[string]*managerEntry),
		calls:    make(map[string]*managerCall),
		watched:  make(map[string]struct{}),
	}
	for _, o := range opts {
		if o != nil {
			o(m)
		}
	}
	if !m.intervalSet {
		m.interval = m.ttl / 2
		if m.interval <= 0 {
			m.interval = m.ttl
		}
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

// Get возвращает инстансы сервиса из кеша или через Resolver.
//
// Если Resolver вернул ошибку, а в кеше есть предыдущее успешное значение,
// Get возвращает его без ошибки. Если значения нет — ошибка оборачивает
// исходную причину (errors.Is работает).
func (m *Manager) Get(ctx context.Context, service string) ([]Instance, error) {
	if m == nil {
		return nil, errors.New("discovery: manager: nil manager")
	}
	if service == "" {
		return nil, fmt.Errorf("discovery: manager: %w: empty service name", ErrInvalidService)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.start()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, fmt.Errorf("discovery: manager: %w", ErrClosed)
	}
	if e := m.entries[service]; e != nil && m.now().Before(e.expires) {
		out := cloneInstances(e.instances)
		m.mu.Unlock()
		return out, nil
	}
	m.mu.Unlock()

	instances, err := m.fetch(ctx, service)
	if err == nil {
		return instances, nil
	}
	if errors.Is(err, ErrClosed) {
		return nil, fmt.Errorf("discovery: manager: %w", ErrClosed)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	m.mu.Lock()
	stale := m.entries[service]
	m.mu.Unlock()
	if stale != nil {
		return cloneInstances(stale.instances), nil
	}
	return nil, fmt.Errorf("discovery: manager: resolve %q: %w", service, err)
}

// Watch добавляет сервис в фоновое обновление, даже если Get для него ещё не
// вызывался; данные читаются через Get. Повторные вызовы идемпотентны.
// Если фоновое обновление отключено (WithRefreshInterval(0)), Watch — no-op.
func (m *Manager) Watch(service string) {
	if m == nil || service == "" {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.watched[service] = struct{}{}
	m.mu.Unlock()

	m.start()
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Shutdown останавливает фоновое обновление при остановке DI-контейнера.
func (m *Manager) Shutdown(context.Context) error { return m.Close() }

// Close останавливает фоновое обновление и ждёт завершения его горутины.
// Идемпотентен: повторные вызовы возвращают nil.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}

	m.mu.Lock()
	if m.closed {
		done, started := m.done, m.started
		m.mu.Unlock()
		if started && done != nil {
			<-done
		}
		return nil
	}
	m.closed = true
	cancel, done, started := m.cancel, m.done, m.started
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started && done != nil {
		<-done
	}
	return nil
}

func (m *Manager) start() {
	m.mu.Lock()
	if m.started || m.closed || m.interval <= 0 {
		m.mu.Unlock()
		return
	}
	m.started = true
	done := make(chan struct{})
	m.done = done
	m.mu.Unlock()

	go m.loop(done)
}

func (m *Manager) loop(done chan struct{}) {
	defer close(done)

	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
		case <-m.kick:
		}
		m.refreshAll()
	}
}

// refreshAll обновляет закешированные и наблюдаемые сервисы последовательно,
// чтобы не плодить горутины.
func (m *Manager) refreshAll() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	services := make([]string, 0, len(m.entries)+len(m.watched))
	for name := range m.entries {
		services = append(services, name)
	}
	for name := range m.watched {
		if _, ok := m.entries[name]; !ok {
			services = append(services, name)
		}
	}
	ctx := m.ctx
	m.mu.Unlock()

	for _, name := range services {
		if ctx.Err() != nil {
			return
		}
		_, _ = m.fetch(ctx, name)
	}
}

// fetch резолвит сервис, дедуплицируя параллельные вызовы, и обновляет кеш
// только при успехе.
func (m *Manager) fetch(ctx context.Context, service string) ([]Instance, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if c := m.calls[service]; c != nil {
		m.mu.Unlock()
		select {
		case <-c.done:
			return cloneInstances(c.instances), c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if m.resolver == nil {
		m.mu.Unlock()
		err := errors.New("discovery: manager: nil resolver")
		m.report(service, err)
		return nil, err
	}
	c := &managerCall{done: make(chan struct{})}
	m.calls[service] = c
	m.mu.Unlock()

	callCtx := ctx
	cancel := func() {}
	if m.timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, m.timeout)
	}
	instances, err := m.resolver.Resolve(callCtx, service)
	cancel()

	m.mu.Lock()
	c.instances = instances
	c.err = err
	if err == nil {
		m.entries[service] = &managerEntry{
			instances: cloneInstances(instances),
			expires:   m.now().Add(m.ttl),
		}
	}
	delete(m.calls, service)
	close(c.done)
	m.mu.Unlock()

	if err != nil {
		m.report(service, err)
		return nil, err
	}
	return cloneInstances(instances), nil
}

func (m *Manager) report(service string, err error) {
	if m.onError != nil {
		m.onError(service, err)
	}
}
