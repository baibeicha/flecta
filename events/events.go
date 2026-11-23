// Package events — типизированная внутрипроцессная шина событий.
//
// Шина автономна: работает без di и не знает о фасаде. Подписка идёт
// по Go-типу события, без строковых топиков.
package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"uuid"
)

var (
	// ErrClosed — шина остановлена.
	ErrClosed = errors.New("events: bus closed")
	// ErrBackpressure — очередь переполнена.
	ErrBackpressure = errors.New("events: queue full")
	// ErrPublishCycle — превышена глубина реентерабельной публикации.
	ErrPublishCycle = errors.New("events: publish cycle")
)

const maxPublishDepth = 32

// Event — конверт доставки: тип, значение, идентификатор, время публикации.
type Event struct {
	Type  reflect.Type
	Value any
	ID    uuid.UUID
	Time  time.Time
}

// Handler — обработчик в middleware-цепочке.
type Handler func(ctx context.Context, e Event) error

// Middleware оборачивает обработчик.
type Middleware func(next Handler) Handler

// Policy — поведение при переполнении очереди Async.
type Policy int

const (
	// BackpressureError — Publish возвращает ErrBackpressure.
	BackpressureError Policy = iota
	// BackpressureDrop — событие отбрасывается.
	BackpressureDrop
	// BackpressureBlock — Publish блокируется; запрещено из воркер-горутины.
	BackpressureBlock
)

// ErrorPolicy — политика ошибок синхронной доставки.
type ErrorPolicy int

const (
	// FailFast останавливает цепочку на первой ошибке.
	FailFast ErrorPolicy = iota
	// JoinErrors собирает все ошибки через errors.Join.
	JoinErrors
)

type busConfig struct {
	workers    int
	queue      int
	policy     Policy
	errHandler func(ctx context.Context, e Event, err error)
	mw         []Middleware
	logger     *slog.Logger
}

// Option — настройка шины.
type Option func(*busConfig)

// WithWorkers задаёт размер пула Async (по умолчанию GOMAXPROCS).
func WithWorkers(n int) Option {
	return func(c *busConfig) {
		if n > 0 {
			c.workers = n
		}
	}
}

// WithQueue задаёт размер очереди Async (по умолчанию 1024).
func WithQueue(n int) Option {
	return func(c *busConfig) {
		if n >= 0 {
			c.queue = n
		}
	}
}

// OnBackpressure задаёт политику переполнения очереди.
func OnBackpressure(p Policy) Option { return func(c *busConfig) { c.policy = p } }

// WithErrorHandler задаёт приёмник ошибок Async (по умолчанию slog).
func WithErrorHandler(fn func(ctx context.Context, e Event, err error)) Option {
	return func(c *busConfig) { c.errHandler = fn }
}

// WithMiddleware добавляет middleware шины.
func WithMiddleware(mw ...Middleware) Option {
	return func(c *busConfig) { c.mw = append(c.mw, mw...) }
}

// WithLogger задаёт логгер шины.
func WithLogger(l *slog.Logger) Option { return func(c *busConfig) { c.logger = l } }

type subConfig struct {
	async    bool
	priority int
	name     string
	policy   ErrorPolicy
}

// SubOption — настройка подписки.
type SubOption func(*subConfig)

// Async доставляет подписку через worker pool с context.WithoutCancel.
func Async() SubOption { return func(c *subConfig) { c.async = true } }

// Priority задаёт порядок вызова: меньшее значение — раньше.
func Priority(n int) SubOption { return func(c *subConfig) { c.priority = n } }

// Named задаёт имя подписки для диагностики.
func Named(name string) SubOption { return func(c *subConfig) { c.name = name } }

// Join собирает ошибки всех синхронных хендлеров вместо fail-fast.
func Join() SubOption { return func(c *subConfig) { c.policy = JoinErrors } }

type subscriber struct {
	typ      reflect.Type
	seq      int
	priority int
	name     string
	async    bool
	policy   ErrorPolicy
	call     func(ctx context.Context, e Event) error
}

type job struct {
	ctx  context.Context
	ev   Event
	subs []*subscriber
}

// Bus — шина событий.
type Bus struct {
	cfg busConfig

	mu       sync.RWMutex
	subs     []*subscriber
	seq      atomic.Int64
	closed   bool
	workersN int

	jobs     chan job
	stop     chan struct{}
	stopOnce sync.Once
	inflight sync.WaitGroup
	workers  sync.WaitGroup
	running  atomic.Int64
}

// New создаёт шину.
func New(opts ...Option) *Bus {
	cfg := busConfig{
		workers: runtime.GOMAXPROCS(0),
		queue:   1024,
		policy:  BackpressureError,
		logger:  slog.Default(),
	}
	cfg.mw = []Middleware{Recover()}
	for _, o := range opts {
		o(&cfg)
	}
	return &Bus{
		cfg:      cfg,
		stop:     make(chan struct{}),
		workersN: cfg.workers,
	}
}

// Publish доставляет событие подписчикам его типа.
func (b *Bus) Publish[E any](ctx context.Context, ev E) error {
	return b.emit(ctx, reflect.TypeFor[E](), ev)
}

// Emit доставляет событие, тип которого известен только в рантайме.
func (b *Bus) Emit(ctx context.Context, ev any) error {
	if ev == nil {
		return errors.New("events: nil event")
	}
	return b.emit(ctx, reflect.TypeOf(ev), ev)
}

func (b *Bus) emit(ctx context.Context, t reflect.Type, ev any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	depth := publishDepth(ctx)
	if depth >= maxPublishDepth {
		return ErrPublishCycle
	}

	b.mu.RLock()
	closed := b.closed
	b.mu.RUnlock()
	if closed {
		return ErrClosed
	}

	env := Event{Type: t, Value: ev, ID: uuid.New(), Time: time.Now()}

	syncSubs, asyncSubs := b.matching(t)
	if len(syncSubs) == 0 && len(asyncSubs) == 0 {
		b.warnNoSubscribers(t)
		return nil
	}

	ctx = withPublishDepth(ctx, depth+1)

	var (
		joined  []error
		failed  error
		joinAll bool
	)
	for _, s := range syncSubs {
		if s.policy == JoinErrors {
			joinAll = true
		}
		err := b.deliver(ctx, s, env)
		if err == nil {
			continue
		}
		if s.policy == FailFast && !joinAll {
			return fmt.Errorf("events: %s: %w", s.name, err)
		}
		if failed == nil {
			failed = fmt.Errorf("events: %s: %w", s.name, err)
		}
		joined = append(joined, fmt.Errorf("%s: %w", s.name, err))
	}

	if len(asyncSubs) > 0 {
		if err := b.enqueue(job{ctx: context.WithoutCancel(ctx), ev: env, subs: asyncSubs}); err != nil {
			return err
		}
	}

	switch {
	case joinAll:
		return errors.Join(joined...)
	default:
		return failed
	}
}

func (b *Bus) matching(t reflect.Type) (syncSubs, asyncSubs []*subscriber) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, s := range b.subs {
		if s.typ != t && !(s.typ.Kind() == reflect.Interface && t.Implements(s.typ)) {
			continue
		}
		if s.async {
			asyncSubs = append(asyncSubs, s)
			continue
		}
		syncSubs = append(syncSubs, s)
	}
	sortSubs(syncSubs)
	sortSubs(asyncSubs)
	return syncSubs, asyncSubs
}

func sortSubs(subs []*subscriber) {
	// Порядок: приоритет, затем регистрация.
	for i := 1; i < len(subs); i++ {
		for j := i; j > 0 && less(subs[j], subs[j-1]); j-- {
			subs[j], subs[j-1] = subs[j-1], subs[j]
		}
	}
}

func less(a, b *subscriber) bool {
	if a.priority != b.priority {
		return a.priority < b.priority
	}
	return a.seq < b.seq
}

func (b *Bus) warnNoSubscribers(t reflect.Type) {
	var mirror reflect.Type
	switch {
	case t.Kind() == reflect.Ptr:
		mirror = t.Elem()
	default:
		mirror = reflect.PointerTo(t)
	}
	b.mu.RLock()
	hasMirror := false
	for _, s := range b.subs {
		if s.typ == mirror {
			hasMirror = true
			break
		}
	}
	b.mu.RUnlock()

	if hasMirror {
		b.cfg.logger.Warn("events: no subscribers, but mirror type has listeners",
			"type", t.String(), "mirror", mirror.String())
		return
	}
	b.cfg.logger.Debug("events: no subscribers", "type", t.String())
}

func (b *Bus) deliver(ctx context.Context, s *subscriber, ev Event) error {
	h := Handler(func(c context.Context, e Event) error { return s.call(c, e) })
	for i := len(b.cfg.mw) - 1; i >= 0; i-- {
		h = b.cfg.mw[i](h)
	}
	return h(ctx, ev)
}

func (b *Bus) enqueue(j job) error {
	b.inflight.Add(1)
	defer b.inflight.Done()

	b.mu.RLock()
	closed := b.closed
	b.mu.RUnlock()
	if closed {
		return ErrClosed
	}

	switch b.cfg.policy {
	case BackpressureBlock:
		select {
		case b.jobs <- j:
			return nil
		case <-b.stop:
			return ErrClosed
		}
	case BackpressureDrop:
		select {
		case b.jobs <- j:
		default:
			b.cfg.logger.Warn("events: queue full, event dropped", "type", j.ev.Type.String())
		}
		return nil
	default:
		select {
		case b.jobs <- j:
			return nil
		default:
			return ErrBackpressure
		}
	}
}

// Subscribe подписывает функцию на события типа E.
func (b *Bus) Subscribe[E any](fn func(ctx context.Context, e E) error, opts ...SubOption) (*Subscription, error) {
	if fn == nil {
		return nil, errors.New("events: nil handler")
	}
	cfg := subConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	s := &subscriber{
		typ:      reflect.TypeFor[E](),
		seq:      int(b.seq.Add(1)),
		priority: cfg.priority,
		name:     cfg.name,
		async:    cfg.async,
		policy:   cfg.policy,
		call: func(ctx context.Context, e Event) error {
			v, ok := e.Value.(E)
			if !ok {
				return fmt.Errorf("events: event value %T is not %s", e.Value, reflect.TypeFor[E]())
			}
			return fn(ctx, v)
		},
	}
	if s.name == "" {
		s.name = s.typ.String()
	}
	return b.addSub(s)
}

// SubscribeAny подписывает type-erased обработчик (граница для фасада).
func (b *Bus) SubscribeAny(t reflect.Type, fn func(ctx context.Context, v any) error, opts ...SubOption) (*Subscription, error) {
	if fn == nil || t == nil {
		return nil, errors.New("events: nil handler or type")
	}
	cfg := subConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	s := &subscriber{
		typ:      t,
		seq:      int(b.seq.Add(1)),
		priority: cfg.priority,
		name:     cfg.name,
		async:    cfg.async,
		policy:   cfg.policy,
		call:     func(ctx context.Context, e Event) error { return fn(ctx, e.Value) },
	}
	if s.name == "" {
		s.name = t.String()
	}
	return b.addSub(s)
}

func (b *Bus) addSub(s *subscriber) (*Subscription, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, ErrClosed
	}
	b.subs = append(b.subs, s)
	if s.async {
		b.startWorkersLocked()
	}
	b.mu.Unlock()

	return &Subscription{bus: b, sub: s}, nil
}

// startWorkersLocked запускает пул; вызывать под b.mu.
func (b *Bus) startWorkersLocked() {
	if b.jobs != nil {
		return
	}
	b.jobs = make(chan job, b.cfg.queue)
	for range b.workersN {
		b.workers.Add(1)
		go b.worker()
	}
}

func (b *Bus) worker() {
	b.running.Add(1)
	defer b.running.Add(-1)
	defer b.workers.Done()

	for {
		select {
		case j := <-b.jobs:
			b.runJob(j)
		case <-b.stop:
			for {
				select {
				case j := <-b.jobs:
					b.runJob(j)
				default:
					return
				}
			}
		}
	}
}

func (b *Bus) runJob(j job) {
	ctx := j.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for _, s := range j.subs {
		if err := b.deliver(ctx, s, j.ev); err != nil {
			b.reportAsyncError(ctx, j.ev, s, err)
		}
	}
}

func (b *Bus) reportAsyncError(ctx context.Context, ev Event, s *subscriber, err error) {
	if b.cfg.errHandler != nil {
		b.cfg.errHandler(ctx, ev, err)
		return
	}
	b.cfg.logger.Error("events: async handler failed",
		"event", ev.Type.String(), "id", ev.ID.String(), "handler", s.name, "err", err)
}

// Shutdown закрывает приём, дренирует очередь и останавливает воркеров.
func (b *Bus) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()

	b.stopOnce.Do(func() { close(b.stop) })
	b.inflight.Wait()

	if b.jobs == nil {
		return nil
	}

	done := make(chan struct{})
	go func() {
		b.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Subscription — активная подписка.
type Subscription struct {
	bus    *Bus
	sub    *subscriber
	closed atomic.Bool
}

// Close отменяет подписку. Идемпотентен.
func (s *Subscription) Close() error {
	if s == nil || s.bus == nil || s.sub == nil {
		return nil
	}
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	b := s.bus
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, cur := range b.subs {
		if cur == s.sub {
			b.subs = append(b.subs[:i], b.subs[i+1:]...)
			break
		}
	}
	return nil
}

// Name возвращает имя подписки для диагностики.
func (s *Subscription) Name() string {
	if s == nil || s.sub == nil {
		return ""
	}
	return s.sub.name
}

// Running сообщает число живых воркер-горутин (для тестов на утечки).
func (b *Bus) Running() int { return int(b.running.Load()) }

// ─── контекст глубины публикации ───────────────────────────────────────────

type depthKey struct{}

func publishDepth(ctx context.Context) int {
	if v, ok := ctx.Value(depthKey{}).(int); ok {
		return v
	}
	return 0
}

func withPublishDepth(ctx context.Context, d int) context.Context {
	return context.WithValue(ctx, depthKey{}, d)
}
