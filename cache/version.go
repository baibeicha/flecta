package cache

import (
	"context"
	"sync"
	"time"
)

// Event — событие кэша для наблюдателей.
type Event struct {
	Op        string // get | set | delete | bump | load
	Namespace string
	Key       string
	Result    string // hit | miss | ok | error
	Duration  time.Duration
	Err       error
}

// Observer получает события кэша (метрики, трейсинг).
type Observer interface {
	Observe(ctx context.Context, ev Event)
}

// ObserverFunc — адаптер функции.
type ObserverFunc func(ctx context.Context, ev Event)

// Observe реализует Observer.
func (f ObserverFunc) Observe(ctx context.Context, ev Event) { f(ctx, ev) }

var (
	observersMu sync.RWMutex
	observers   []Observer
)

// RegisterObserver регистрирует наблюдателя (например, web/metrics).
func RegisterObserver(o Observer) {
	if o == nil {
		return
	}
	observersMu.Lock()
	defer observersMu.Unlock()
	observers = append(observers, o)
}

// Notify рассылает событие наблюдателям (вызывается драйверами и ядром).
func Notify(ctx context.Context, ev Event) {
	observersMu.RLock()
	if len(observers) == 0 {
		observersMu.RUnlock()
		return
	}
	list := append([]Observer(nil), observers...)
	observersMu.RUnlock()

	for _, o := range list {
		o.Observe(ctx, ev)
	}
}

// VersionCache кэширует чтения версий тегов на ttl (по умолчанию 1s).
// Bump инвалидирует локальные версии сразу после успешного bump в бэкенде.
type VersionCache struct {
	Cache

	ttl  time.Duration
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]versionEntry
}

type versionEntry struct {
	version uint64
	expires time.Time
}

// NewVersionCache оборачивает Cache локальным кэшем версий.
func NewVersionCache(c Cache, ttl time.Duration) Cache {
	if ttl <= 0 {
		ttl = time.Second
	}
	return &VersionCache{
		Cache: c,
		ttl:   ttl,
		now:   time.Now,
		seen:  make(map[string]versionEntry),
	}
}

// Version читает версию из локального кэша или из бэкенда.
func (v *VersionCache) Version(ctx context.Context, tag string) (uint64, error) {
	now := v.now()
	v.mu.Lock()
	if e, ok := v.seen[tag]; ok && now.Before(e.expires) {
		v.mu.Unlock()
		return e.version, nil
	}
	v.mu.Unlock()

	ver, err := v.Cache.Version(ctx, tag)
	if err != nil {
		return 0, err
	}
	v.mu.Lock()
	v.seen[tag] = versionEntry{version: ver, expires: now.Add(v.ttl)}
	v.mu.Unlock()
	return ver, nil
}

// Bump инкрементирует версии в бэкенде и сбрасывает локальные записи.
func (v *VersionCache) Bump(ctx context.Context, tags ...string) error {
	if err := v.Cache.Bump(ctx, tags...); err != nil {
		return err
	}
	v.mu.Lock()
	for _, tag := range tags {
		delete(v.seen, tag)
	}
	v.mu.Unlock()
	return nil
}

// Invalidate сбрасывает локально закэшированную версию тега, не обращаясь к
// бэкенду. Следующий Version перечитает версию из бэкенда.
//
// Метод предназначен для обработки уведомлений об инвалидации из других
// процессов: после Bump, сделанного в соседнем процессе, локальный кэш версий
// хранил бы старое значение до истечения ttl. VersionCache по-прежнему
// удовлетворяет Cache; вызвать Invalidate можно через утверждение типа или
// передав метод в cache/redis.Cache.Watch:
//
//	vc := cache.NewVersionCache(c, time.Second).(*cache.VersionCache)
//	go c.Watch(ctx, vc.Invalidate)
func (v *VersionCache) Invalidate(tag string) {
	if v == nil {
		return
	}
	v.mu.Lock()
	delete(v.seen, tag)
	v.mu.Unlock()
}
