package storeredis

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/redis/go-redis/v9"
)

const (
	// DefaultReplayPrefix — префикс ключей использованных DPoP jti.
	DefaultReplayPrefix = "flecta:dpop:jti:"
	// DefaultReplayTTL — TTL записи jti, когда Seen получил ttl <= 0.
	DefaultReplayTTL = 10 * time.Minute
	// replayValue — значение ключа jti: содержимое не читается,
	// важен только факт атомарного SET NX.
	replayValue = "1"
)

// ReplayClient — минимальная часть go-redis, нужная ReplayCache.
type ReplayClient interface {
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
}

// *redis.Client реализует ReplayClient.
var _ ReplayClient = (*redis.Client)(nil)

// ReplayOption настраивает ReplayCache.
type ReplayOption func(*ReplayCache)

// WithReplayPrefix задаёт префикс ключей (по умолчанию DefaultReplayPrefix).
// Пустая строка означает ключи без префикса.
func WithReplayPrefix(p string) ReplayOption {
	return func(c *ReplayCache) { c.prefix = p }
}

// ReplayCache — общий для нескольких инстансов кэш использованных DPoP jti
// (защита от replay, RFC 9449): SET NX по ключу Prefix+jti с TTL.
//
// Состояния кэш не хранит, поэтому безопасен для одновременного использования;
// атомарность обеспечивает Redis. Нулевое значение непригодно — используйте
// NewReplayCache.
type ReplayCache struct {
	client ReplayClient
	prefix string
}

// ReplayCache реализует dpop.ReplayStore.
var _ dpop.ReplayStore = (*ReplayCache)(nil)

// NewReplayCache создаёт кэш поверх клиента.
func NewReplayCache(client ReplayClient, opts ...ReplayOption) *ReplayCache {
	c := &ReplayCache{
		client: client,
		prefix: DefaultReplayPrefix,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Seen сообщает, встречался ли jti раньше, и атомарно помечает новый jti
// на ttl. true — повтор (proof нужно отклонить), false — jti увиден впервые.
//
// Пустой jti — ошибка: без идентификатора проверка повтора невозможна.
// Неположительный ttl заменяется на DefaultReplayTTL. Ошибки клиента
// возвращаются как есть (обёрнутыми): трактовать их как «не видели» нельзя,
// иначе replay-защита отключается при недоступном Redis.
func (c *ReplayCache) Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error) {
	if c == nil || c.client == nil {
		return false, errors.New("auth/storeredis: dpop replay: nil client")
	}
	if jti == "" {
		return false, errors.New("auth/storeredis: dpop replay: empty jti")
	}
	if ttl <= 0 {
		ttl = DefaultReplayTTL
	}

	key := c.prefix + jti
	fresh, err := c.client.SetNX(ctx, key, replayValue, ttl).Result()
	if err != nil {
		return false, fmt.Errorf("auth/storeredis: dpop replay: setnx %q: %w", key, err)
	}
	return !fresh, nil
}
