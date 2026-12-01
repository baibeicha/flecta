// Package redis — Redis-драйвер кэша flecta/cache.
//
// Драйвер реализует cache.Cache поверх go-redis:
//
//	client, err := cacheredis.Connect(ctx, &cacheredis.Section{Addr: "localhost:6379"})
//	if err != nil {
//		return err
//	}
//	defer client.Close()
//	c := cacheredis.New(client)
//	if err := cache.SetJSON(ctx, c, "users:1", user, time.Minute); err != nil {
//		return err
//	}
//
// Ключи данных — Prefix+key, версии тегов — Prefix+"ver:"+tag. Префикс
// позволяет нескольким приложениям делить один Redis: их ключи и пространства
// версий не пересекаются. Ключи версий живут без TTL: истёкший счётчик
// вернулся бы к 0, и записи, записанные до Bump, снова стали бы читаемыми.
//
// Bump не только увеличивает версии, но и публикует теги в канал
// Prefix+"invalidate". Watch подписывается на этот канал: так VersionCache в
// соседних процессах узнаёт об инвалидации, не дожидаясь истечения своего
// локального TTL версий. Публикация — best-effort уведомление: Incr уже
// выполнен, поэтому ошибка Publish возвращается, но не отменяет bump.
//
// Для защиты от cache stampede между процессами есть Locker:
//
//	locker := cacheredis.NewLocker(client)
//	v, err := cache.LockedGetOrLoad(ctx, c, locker, key, time.Minute, load)
//
// Locker берёт ключ через SET NX с уникальным токеном и снимает его
// Lua-скриптом, который удаляет ключ только при совпадении токена.
//
// Для использования через DI вызовите Enable — он регистрирует секцию
// flecta.cache.redis и компонент *Cache (тип реализует cache.Cache):
//
//	cacheredis.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil { ... }
//	c, err := di.Resolve[cacheredis.Cache](app.Container())
//
// Enable идемпотентен: повторные вызовы ничего не регистрируют заново.
package redis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/config"
	"github.com/redis/go-redis/v9"
)

const (
	// DefaultAddr — адрес Redis по умолчанию.
	DefaultAddr = "localhost:6379"
	// DefaultPrefix — префикс ключей по умолчанию.
	DefaultPrefix = "flecta:cache:"
	// DefaultTTL — TTL записей по умолчанию; совпадает с cache.DefaultTTL,
	// чтобы ядро и драйвер одинаково понимали «TTL по умолчанию».
	DefaultTTL = cache.DefaultTTL
	// versionInfix — часть ключа версии между префиксом и тегом:
	// Prefix+versionInfix+tag.
	versionInfix = "ver:"
	// pingTimeout — таймаут проверки соединения в Connect.
	pingTimeout = 2 * time.Second
)

// Section — секция конфига flecta.cache.redis.
//
// Значения по умолчанию проставляет config.Loader по тегам default, поэтому
// в файле конфига секцию можно не указывать целиком.
type Section struct {
	Addr     string        `json:"addr" default:"localhost:6379"`
	Username string        `json:"username"`
	Password config.Secret `json:"password"`
	DB       int           `json:"db" default:"0"`
	Prefix   string        `json:"prefix" default:"flecta:cache:"`
	TTL      time.Duration `json:"ttl" default:"5m"`
	// TLS — параметры TLS-подключения к Redis (см. TLSSection). nil означает
	// plaintext, допустимый только для loopback либо при явном allow_insecure.
	TLS *TLSSection `json:"tls"`
}

// Client — минимальная часть go-redis, чтобы тестировать без сервера.
type Client interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
	Incr(ctx context.Context, key string) *redis.IntCmd
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
	Publish(ctx context.Context, channel string, message any) *redis.IntCmd
	Subscribe(ctx context.Context, channels ...string) *redis.PubSub
}

// *redis.Client реализует Client.
var _ Client = (*redis.Client)(nil)

// Option настраивает Cache.
type Option func(*Cache)

// WithPrefix задаёт префикс ключей (по умолчанию DefaultPrefix).
// Префикс подставляется как есть, без разделителя: WithPrefix("app:") даёт
// ключи "app:"+key.
func WithPrefix(prefix string) Option {
	return func(c *Cache) { c.prefix = prefix }
}

// WithTTL задаёт TTL записей по умолчанию — он используется, когда Set
// получил неположительный TTL. Неположительное значение означает «без
// истечения»: такие записи живут до Delete.
func WithTTL(ttl time.Duration) Option {
	return func(c *Cache) { c.ttl = ttl }
}

// Cache — Redis-реализация cache.Cache.
type Cache struct {
	client      Client
	prefix      string
	ttl         time.Duration
	ownedClient io.Closer
	closeOnce   sync.Once
	closeErr    error
}

// Close закрывает внутренний клиент Redis, если он был создан через Enable/DI.
func (c *Cache) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		if c.ownedClient != nil {
			c.closeErr = c.ownedClient.Close()
		}
	})
	return c.closeErr
}

// Shutdown закрывает внутренний клиент Redis при остановке DI-контейнера.
func (c *Cache) Shutdown(context.Context) error { return c.Close() }

// Cache реализует cache.Cache.
var _ cache.Cache = (*Cache)(nil)

// New создаёт драйвер поверх клиента. По умолчанию используются DefaultPrefix
// и DefaultTTL; опции применяются в порядке передачи.
func New(client Client, opts ...Option) *Cache {
	c := &Cache{
		client: client,
		prefix: DefaultPrefix,
		ttl:    DefaultTTL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// key возвращает ключ данных: prefix+key.
func (c *Cache) key(key string) string { return c.prefix + key }

// versionKey возвращает ключ версии тега: prefix+"ver:"+tag.
func (c *Cache) versionKey(tag string) string { return c.prefix + versionInfix + tag }

// expiration выбирает TTL записи: неположительный ttl заменяется TTL по
// умолчанию, а неположительный TTL по умолчанию означает запись без
// истечения (redis получает 0).
func (c *Cache) expiration(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		ttl = c.ttl
	}
	if ttl < 0 {
		ttl = 0
	}
	return ttl
}

// Get читает значение по ключу. Промах (redis.Nil) — (nil, false, nil);
// ошибки клиента возвращаются обёрнутыми.
func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error) {
	start := time.Now()
	raw, err := c.client.Get(ctx, c.key(key)).Result()
	switch {
	case err == nil:
		notify(ctx, "get", key, "hit", start, nil)
		return []byte(raw), true, nil
	case errors.Is(err, redis.Nil):
		notify(ctx, "get", key, "miss", start, nil)
		return nil, false, nil
	default:
		err = fmt.Errorf("cache/redis: get %q: %w", c.key(key), err)
		notify(ctx, "get", key, "error", start, err)
		return nil, false, err
	}
}

// Set записывает значение. Неположительный ttl означает TTL по умолчанию
// (см. WithTTL); значение уходит в Redis как []byte без сериализации.
func (c *Cache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	start := time.Now()
	if err := c.client.Set(ctx, c.key(key), val, c.expiration(ttl)).Err(); err != nil {
		err = fmt.Errorf("cache/redis: set %q: %w", c.key(key), err)
		notify(ctx, "set", key, "error", start, err)
		return err
	}
	notify(ctx, "set", key, "ok", start, nil)
	return nil
}

// Delete удаляет ключ. Отсутствие ключа ошибкой не считается: redis.Del
// возвращает 0 удалённых.
func (c *Cache) Delete(ctx context.Context, key string) error {
	start := time.Now()
	if err := c.client.Del(ctx, c.key(key)).Err(); err != nil {
		err = fmt.Errorf("cache/redis: delete %q: %w", c.key(key), err)
		notify(ctx, "delete", key, "error", start, err)
		return err
	}
	notify(ctx, "delete", key, "ok", start, nil)
	return nil
}

// Version читает версию тега (Prefix+"ver:"+tag). Отсутствие версии и
// непарсящееся значение дают 0 — «версий ещё не было»; ошибки клиента
// возвращаются, чтобы VersionedKey не строил ключ по неверной версии.
func (c *Cache) Version(ctx context.Context, tag string) (uint64, error) {
	raw, err := c.client.Get(ctx, c.versionKey(tag)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return 0, nil
		}
		return 0, fmt.Errorf("cache/redis: version %q: %w", tag, err)
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		// Мусор в ключе версии равносилен отсутствию версии: 0 безопаснее
		// мусорного значения, из которого получился бы неповторяемый ключ.
		return 0, nil
	}
	return v, nil
}

// Bump увеличивает версии тегов: по одному Incr на тег, каждый Incr атомарен.
// После успешного Incr тег публикуется в канал Prefix+"invalidate", чтобы
// соседние процессы сбросили локально закэшированные версии.
//
// Сбой одного тега не мешает остальным — попытка делается для всех, а ошибки
// объединяются (errors.Is видит каждую). Ошибка публикации не отменяет уже
// выполненный Incr и тоже попадает в общий результат: версия изменена, но
// уведомление могло не дойти, и соседние процессы увидят её только после
// истечения своего локального TTL версий.
func (c *Cache) Bump(ctx context.Context, tags ...string) error {
	var errs []error
	for _, tag := range tags {
		start := time.Now()
		if _, err := c.client.Incr(ctx, c.versionKey(tag)).Result(); err != nil {
			err = fmt.Errorf("cache/redis: bump %q: %w", tag, err)
			notify(ctx, "bump", tag, "error", start, err)
			errs = append(errs, err)
			continue
		}
		notify(ctx, "bump", tag, "ok", start, nil)
		if err := c.publishInvalidate(ctx, tag); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// notify рассылает событие наблюдателям. Namespace и Key — логические (без
// префикса): метрики не должны зависеть от настройки префикса.
func notify(ctx context.Context, op, key, result string, start time.Time, err error) {
	cache.Notify(ctx, cache.Event{
		Op:        op,
		Namespace: cache.NamespaceOf(key),
		Key:       key,
		Result:    result,
		Duration:  time.Since(start),
		Err:       err,
	})
}

// Connect создаёт клиент go-redis и проверяет соединение Ping'ом с таймаутом
// 2s. При сбое Ping клиент закрывается, чтобы не оставлять пул соединений.
//
// Транспорт проверяется до сети (см. optionsFromSection): TLS из секции либо
// loopback-адрес; plaintext вне loopback допускается только при явном
// allow_insecure.
func Connect(ctx context.Context, cfg *Section) (*redis.Client, error) {
	opts, err := optionsFromSection(cfg)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	client := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("cache/redis: ping %s: %w", opts.Addr, err)
	}
	return client, nil
}

type moduleKey struct{}

// Module возвращает stateless-бандл cache/redis (секция flecta.cache.redis и *Cache).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("cache.redis")),
		flecta.Of(newFromSection),
	)
}

// Enable регистрирует секцию flecta.cache.redis и компонент *Cache в flecta.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// newFromSection создаёт драйвер по секции flecta.cache.redis. Нулевые Prefix
// и TTL трактуются как значения по умолчанию: вручную собранная секция без
// config.Loader не должна давать беспрефиксные ключи и записи без истечения.
func newFromSection(ctx context.Context, cfg *Section) (*Cache, error) {
	client, err := Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	prefix, ttl := cfg.Prefix, cfg.TTL
	if prefix == "" {
		prefix = DefaultPrefix
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	c := New(client, WithPrefix(prefix), WithTTL(ttl))
	c.ownedClient = client
	return c, nil
}
