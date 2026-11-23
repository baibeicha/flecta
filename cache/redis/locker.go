package redis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/baibeicha/flecta/cache"
)

const (
	// DefaultLockTTL — TTL аренды блокировки по умолчанию. Используется,
	// когда Acquire получил неположительный ttl.
	DefaultLockTTL = 10 * time.Second
	// DefaultLockPrefix — префикс ключей блокировок: DefaultLockPrefix+key.
	// Он не зависит от префикса кэша (WithPrefix): Locker создаётся без
	// доступа к Cache и не знает его настройки.
	DefaultLockPrefix = DefaultPrefix + "lock:"
)

// acquireLockScript атомарно ставит блокировку: SET key token NX PX ttl.
// Скрипт возвращает 1, если ключ был свободен, и 0, если его уже заняли.
const acquireLockScript = `
if redis.call("SET", KEYS[1], ARGV[1], "NX", "PX", ARGV[2]) then
	return 1
end
return 0
`

// releaseLockScript атомарно удаляет блокировку только при совпадении
// токена. Проверка и удаление в одном скрипте не дают снять чужую
// блокировку, если наша аренда истекла и ключ уже занял другой процесс.
const releaseLockScript = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`

// Locker — Redis-реализация cache.Locker.
//
// Блокировка ставится Lua-скриптом с SET key token NX PX ttl: постановка
// атомарна, у токена уникальное значение, а TTL не даёт упавшему владельцу
// держать ключ вечно. Снятие — второй Lua-скрипт, который удаляет ключ,
// только если в нём всё ещё наш токен.
//
// Нулевое значение непригодно: используйте NewLocker.
type Locker struct {
	client Client
}

// Locker реализует cache.Locker.
var _ cache.Locker = (*Locker)(nil)

// NewLocker создаёт локер поверх клиента. ttl аренды задаётся при каждом
// вызове Acquire; неположительное значение означает DefaultLockTTL.
func NewLocker(client Client) *Locker {
	return &Locker{client: client}
}

// Acquire пытается взять блокировку key на ttl.
//
// Возвращает release, ok, err в соответствии с cache.Locker. release
// освобождает блокировку best-effort: ошибки Eval игнорируются, потому что
// ключ всё равно исчезнет по TTL, а сигнатуры release не позволяют их
// вернуть. Вызов release после истечения аренды безопасен: чужой ключ не
// удаляется.
func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (func(), bool, error) {
	if l == nil || l.client == nil {
		return nil, false, errors.New("cache/redis: lock: nil client")
	}
	if ttl <= 0 {
		ttl = DefaultLockTTL
	}
	token, err := newLockToken()
	if err != nil {
		return nil, false, fmt.Errorf("cache/redis: lock token: %w", err)
	}

	lockKey := DefaultLockPrefix + key
	ttlMS := ttl.Milliseconds()
	if ttlMS < 1 {
		ttlMS = 1
	}
	acquired, err := l.client.Eval(ctx, acquireLockScript, []string{lockKey}, token, ttlMS).Int64()
	if err != nil {
		return nil, false, fmt.Errorf("cache/redis: acquire lock %q: %w", lockKey, err)
	}
	if acquired == 0 {
		return nil, false, nil
	}

	release := func() {
		// Блокировку нужно снять, даже если контекст вызывающего уже отменён:
		// отмена запроса не должна оставлять ключ до истечения TTL.
		releaseCtx := context.WithoutCancel(ctx)
		_, _ = l.client.Eval(releaseCtx, releaseLockScript, []string{lockKey}, token).Result()
	}
	return release, true, nil
}

// newLockToken возвращает криптографически случайный токен блокировки.
func newLockToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
