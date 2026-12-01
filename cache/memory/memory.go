// Package memory — in-memory LRU-драйвер для flecta/cache.
//
// Значения хранятся в памяти процесса: порядок использования — в
// container/list, доступ по ключу — в map. Все методы безопасны для
// конкурентного доступа, горутин драйвер не запускает, а истёкшие записи
// вычищаются лениво — при чтении ключа.
//
//	c := memory.New(&memory.Section{MaxEntries: 1000, DefaultTTL: time.Minute})
//	if err := c.Set(ctx, "users:v1:by_id:1", raw, time.Minute); err != nil { ... }
//	raw, ok, err := c.Get(ctx, "users:v1:by_id:1")
//
// Cache реализует cache.Cache, поэтому его можно подключить и через граф
// компонентов:
//
//	memory.Enable() // секция flecta.cache.memory и *memory.Cache
package memory

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/cache"
)

const (
	// defaultMaxEntries — ёмкость LRU, если MaxEntries не задан или <= 0.
	defaultMaxEntries = 10000
	// defaultTTL — TTL по умолчанию, если DefaultTTL не задан или <= 0.
	defaultTTL = cache.DefaultTTL
)

// Section — секция конфига flecta.cache.memory.
type Section struct {
	// MaxEntries — максимальное число записей; при переполнении вытесняется
	// самая давно использованная.
	MaxEntries int `json:"max_entries" default:"10000"`
	// DefaultTTL — TTL для Set с нулевым или отрицательным ttl.
	DefaultTTL time.Duration `json:"default_ttl" default:"5m"`
}

// entry — запись кэша: значение и момент, до которого она жива.
type entry struct {
	key     string
	val     []byte
	expires time.Time
}

// Cache — in-memory LRU-кэш, реализация cache.Cache.
//
// Нулевое значение готово к использованию и получает дефолты; обычный путь
// создания — New.
type Cache struct {
	mu       sync.Mutex
	max      int
	ttl      time.Duration
	now      func() time.Time
	lru      *list.List
	items    map[string]*list.Element
	versions map[string]uint64
}

var _ cache.Cache = (*Cache)(nil)

// New создаёт кэш по секции конфига.
//
// nil, нулевая или отрицательная ёмкость и нулевой или отрицательный TTL
// заменяются дефолтами: 10000 записей и 5 минут.
func New(cfg *Section) *Cache {
	return newWithClock(cfg, time.Now)
}

// newWithClock — конструктор с подменяемыми часами: TTL-тесты не спят.
func newWithClock(cfg *Section, clock func() time.Time) *Cache {
	c := &Cache{now: clock}
	if cfg != nil {
		c.max = cfg.MaxEntries
		c.ttl = cfg.DefaultTTL
	}
	c.init() // конструктор ещё не опубликовал c, блокировка не нужна
	return c
}

// init доинициализирует поля дефолтами и пустыми контейнерами.
//
// Вызывается из конструктора до публикации Cache и из методов под c.mu:
// так нулевое значение Cache тоже работает.
func (c *Cache) init() {
	if c.now == nil {
		c.now = time.Now
	}
	if c.max <= 0 {
		c.max = defaultMaxEntries
	}
	if c.ttl <= 0 {
		c.ttl = defaultTTL
	}
	if c.lru == nil {
		c.lru = list.New()
	}
	if c.items == nil {
		c.items = make(map[string]*list.Element)
	}
	if c.versions == nil {
		c.versions = make(map[string]uint64)
	}
}

// Get читает значение по ключу.
//
// Промах — (nil, false, nil): ключа нет либо истёк TTL, причём истёкшая
// запись удаляется. Найденная запись становится самой свежей в LRU.
// Возвращённый срез — копия: изменения не задевают хранилище.
func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error) {
	start := time.Now()
	if c == nil {
		return nil, false, nil
	}

	c.mu.Lock()
	c.init()
	el, ok := c.items[key]
	if !ok {
		c.mu.Unlock()
		observeGet(ctx, key, "miss", start)
		return nil, false, nil
	}
	e := el.Value.(*entry)
	if !c.now().Before(e.expires) {
		c.removeLocked(el)
		c.mu.Unlock()
		observeGet(ctx, key, "miss", start)
		return nil, false, nil
	}
	c.lru.MoveToFront(el)
	val := append([]byte(nil), e.val...)
	c.mu.Unlock()

	observeGet(ctx, key, "hit", start)
	return val, true, nil
}

// Set записывает значение с TTL (0 или меньше — DefaultTTL секции).
//
// Значение копируется, поэтому вызывающий может менять свой буфер. При
// переполнении вытесняется самая давно использованная запись.
func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	start := time.Now()
	if c == nil {
		return nil
	}

	c.mu.Lock()
	c.init()
	if ttl <= 0 {
		ttl = c.ttl
	}
	stored := append([]byte(nil), val...)
	now := c.now()
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry)
		e.val = stored
		e.expires = now.Add(ttl)
		c.lru.MoveToFront(el)
	} else {
		e := &entry{key: key, val: stored, expires: now.Add(ttl)}
		c.items[key] = c.lru.PushFront(e)
	}
	for c.lru.Len() > c.max {
		c.removeLocked(c.lru.Back())
	}
	c.mu.Unlock()

	observeOp(ctx, "set", key, start, nil)
	return nil
}

// Delete удаляет ключ; отсутствующий ключ — не ошибка.
func (c *Cache) Delete(ctx context.Context, key string) error {
	start := time.Now()
	if c == nil {
		return nil
	}

	c.mu.Lock()
	c.init()
	c.removeLocked(c.items[key]) // removeLocked терпит nil: ключа может не быть
	c.mu.Unlock()

	observeOp(ctx, "delete", key, start, nil)
	return nil
}

// Version возвращает текущую версию тега; 0 — тег ещё не увеличивали.
func (c *Cache) Version(_ context.Context, tag string) (uint64, error) {
	if c == nil {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.versions[tag], nil // чтение nil-map безопасно
}

// Bump инкрементирует версии тегов; повтор тега в одном вызове считается
// отдельным инкрементом.
func (c *Cache) Bump(ctx context.Context, tags ...string) error {
	start := time.Now()
	if c == nil || len(tags) == 0 {
		return nil
	}

	c.mu.Lock()
	c.init()
	for _, tag := range tags {
		c.versions[tag]++
	}
	c.mu.Unlock()

	for _, tag := range tags {
		observeOp(ctx, "bump", tag, start, nil)
	}
	return nil
}

// Len возвращает число записей, включая ещё не вычищенные истёкшие.
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		return 0
	}
	return c.lru.Len()
}

// removeLocked удаляет элемент LRU и его запись из map.
// Вызывается под c.mu; nil-элемент игнорируется.
func (c *Cache) removeLocked(el *list.Element) {
	if el == nil {
		return
	}
	c.lru.Remove(el)
	delete(c.items, el.Value.(*entry).key)
}

// observeGet сообщает наблюдателям о чтении: result — "hit" или "miss".
func observeGet(ctx context.Context, key, result string, start time.Time) {
	cache.Notify(ctx, cache.Event{
		Op:        "get",
		Namespace: cache.NamespaceOf(key),
		Key:       key,
		Result:    result,
		Duration:  time.Since(start),
	})
}

// observeOp сообщает наблюдателям об изменении: set, delete, bump.
// result — "ok", а при ошибке — "error".
func observeOp(ctx context.Context, op, key string, start time.Time, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	cache.Notify(ctx, cache.Event{
		Op:        op,
		Namespace: cache.NamespaceOf(key),
		Key:       key,
		Result:    result,
		Duration:  time.Since(start),
		Err:       err,
	})
}

type moduleKey struct{}

// Module возвращает stateless-бандл cache/memory (секция flecta.cache.memory и *Cache).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("cache.memory")),
		flecta.Of(func(cfg *Section) *Cache { return New(cfg) }),
	)
}

// Enable регистрирует драйвер в flecta: секцию flecta.cache.memory и
// компонент *Cache. Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
