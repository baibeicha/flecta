// Package storeredis — Redis-хранилище серверных сессий для flecta/auth.
//
// Драйвер регистрируется под именем "redis" при импорте пакета:
//
//	import _ "github.com/baibeicha/flecta/auth/storeredis"
//
// Сессия хранится одной JSON-записью по ключу Prefix+id; TTL записи
// ограничен временем жизни сессии. Параллельно поддерживается индекс
// subject → сессии — множество Prefix+"sub:"+subject с идентификаторами
// сессий, — поэтому Store реализует auth.SubjectStore (OIDC back-channel
// logout: удалить все сессии субъекта).
//
// Пакет также содержит ReplayCache — кэш использованных DPoP jti
// (SET NX + TTL), реализующий dpop.ReplayStore; см. replay.go.
package storeredis

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/baibeicha/flecta/auth"
	"github.com/redis/go-redis/v9"
)

const (
	// DefaultPrefix — префикс ключей сессий по умолчанию.
	DefaultPrefix = "flecta:session:"
	// DefaultTTL — время жизни записи сессии по умолчанию.
	DefaultTTL = 24 * time.Hour
	// DefaultAddr — адрес Redis по умолчанию.
	DefaultAddr = "localhost:6379"
	// pingTimeout — таймаут проверки соединения при создании store.
	pingTimeout = 2 * time.Second
	// subjectInfix — часть ключа индекса между префиксом и субъектом:
	// Prefix+subjectInfix+subject.
	subjectInfix = "sub:"
)

// ErrIndex — индекс subject → сессии обновить не удалось.
//
// Для Put это значит, что сессия уже записана (SET прошёл), но её членство
// в множестве субъекта отсутствует или устарело: сессия живёт до конца своего
// TTL, а DeleteBySubject её не найдёт, пока Put не повторят. Откатывать SET
// нечем: DEL по id стёр бы и прежнюю запись, а Expire/отложенного удаления
// в минимальном Client нет. Ошибка не скрывается именно потому, что логировать
// пакету нечем — решение остаётся за вызывающим.
//
// Для Delete и DeleteBySubject это значит, что сессия удалена, а элемент
// индекса остался «хвостом». Такой хвост безвреден: он указывает на
// несуществующий ключ, а повторная чистка (Delete/DeleteBySubject) его убирает.
var ErrIndex = errors.New("auth/storeredis: session index update failed")

// Client — минимальная часть go-redis, чтобы тестировать без сервера.
type Client interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd

	// SAdd, SRem, SMembers и Expire обслуживают индекс subject → сессии.
	SAdd(ctx context.Context, key string, members ...any) *redis.IntCmd
	SRem(ctx context.Context, key string, members ...any) *redis.IntCmd
	SMembers(ctx context.Context, key string) *redis.StringSliceCmd
	Expire(ctx context.Context, key string, ttl time.Duration) *redis.BoolCmd
}

// *redis.Client реализует Client.
var _ Client = (*redis.Client)(nil)

// Option настраивает Store.
type Option func(*Store)

// WithPrefix задаёт префикс ключей (по умолчанию DefaultPrefix).
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// WithTTL задаёт TTL записей по умолчанию (по умолчанию DefaultTTL).
func WithTTL(ttl time.Duration) Option {
	return func(s *Store) { s.ttl = ttl }
}

// Store — Redis-хранилище сессий: одна JSON-запись на сессию плюс индекс
// subject → сессии.
type Store struct {
	client      Client
	prefix      string
	ttl         time.Duration
	ownedClient io.Closer
	closeOnce   sync.Once
	closeErr    error
}

// Close закрывает внутренний клиент Redis, если он был создан через DI/фабрику.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		if s.ownedClient != nil {
			s.closeErr = s.ownedClient.Close()
		}
	})
	return s.closeErr
}

// Shutdown закрывает внутренний клиент Redis при остановке DI-контейнера.
func (s *Store) Shutdown(context.Context) error { return s.Close() }

// Store реализует auth.Store и auth.SubjectStore.
var (
	_ auth.Store        = (*Store)(nil)
	_ auth.SubjectStore = (*Store)(nil)
)

// New создаёт хранилище поверх клиента.
func New(client Client, opts ...Option) *Store {
	s := &Store{
		client: client,
		prefix: DefaultPrefix,
		ttl:    DefaultTTL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// key возвращает ключ Redis для идентификатора сессии.
func (s *Store) key(id string) string { return s.prefix + id }

// subjectKey возвращает ключ индекса subject → сессии.
func (s *Store) subjectKey(subject string) string { return s.prefix + subjectInfix + subject }

// Get читает сессию по идентификатору и возвращает её копию.
// Промах (нет ключа), ошибка клиента и битый JSON трактуются как (nil, false).
func (s *Store) Get(ctx context.Context, id string) (*auth.Session, bool) {
	raw, err := s.client.Get(ctx, s.key(id)).Result()
	if err != nil {
		// redis.Nil — ключа нет; прочие ошибки клиента — тоже промах.
		return nil, false
	}
	var sess auth.Session
	if err := json.Unmarshal([]byte(raw), &sess); err != nil {
		return nil, false
	}
	return &sess, true
}

// Put сохраняет сессию: TTL равен остатку до sess.Expires, иначе — Store.TTL.
// Неположительный TTL означает запись без истечения.
//
// После успешного SET идентификатор добавляется в индекс субъекта, а индекс
// получает тот же TTL (при TTL <= 0 Expire не вызывается). Сбой SAdd/Expire
// не откатывает сессию — она уже записана и остаётся рабочей, — но
// возвращается ошибка, обёрнутая в ErrIndex (см. его документацию).
func (s *Store) Put(ctx context.Context, id string, sess *auth.Session) error {
	if sess == nil {
		return fmt.Errorf("auth/storeredis: put %q: nil session", id)
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		return fmt.Errorf("auth/storeredis: put %q: marshal session: %w", id, err)
	}
	ttl := s.expiration(sess)
	if err := s.client.Set(ctx, s.key(id), raw, ttl).Err(); err != nil {
		return fmt.Errorf("auth/storeredis: put %q: %w", id, err)
	}
	if err := s.index(ctx, id, sess.Subject, ttl); err != nil {
		return fmt.Errorf("auth/storeredis: put %q: %w", id, err)
	}
	return nil
}

// index добавляет id в множество субъекта и переносит на множество TTL сессии.
// Повторный вызов идемпотентен: SAdd не дублирует члена, Expire сдвигает TTL.
func (s *Store) index(ctx context.Context, id, subject string, ttl time.Duration) error {
	index := s.subjectKey(subject)
	if err := s.client.SAdd(ctx, index, id).Err(); err != nil {
		return fmt.Errorf("%w (sadd %q: %w)", ErrIndex, index, err)
	}
	if ttl <= 0 {
		// Сессия без истечения — и индекс без TTL.
		return nil
	}
	if err := s.client.Expire(ctx, index, ttl).Err(); err != nil {
		return fmt.Errorf("%w (expire %q: %w)", ErrIndex, index, err)
	}
	return nil
}

// expiration вычисляет TTL записи: остаток до Expires, иначе Store.TTL;
// 0 (без истечения) для неположительного TTL.
func (s *Store) expiration(sess *auth.Session) time.Duration {
	ttl := s.ttl
	if now := time.Now(); sess.Expires.After(now) {
		ttl = sess.Expires.Sub(now)
	}
	if ttl <= 0 {
		return 0
	}
	return ttl
}

// subjectOf читает subject сессии id для чистки индекса.
// ok=false — записи нет, она пуста или это битый JSON: subject неизвестен,
// но для удаления это не ошибка. Ошибка клиента (кроме redis.Nil)
// возвращается как есть: субъект неизвестен, и удалять запись вслепую нельзя,
// иначе индекс осиротеет.
func (s *Store) subjectOf(ctx context.Context, id string) (subject string, ok bool, err error) {
	raw, err := s.client.Get(ctx, s.key(id)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get %q: %w", s.key(id), err)
	}
	var sess auth.Session
	if err := json.Unmarshal([]byte(raw), &sess); err != nil {
		return "", false, nil
	}
	return sess.Subject, true, nil
}

// Delete удаляет сессию и её членство в индексе субъекта.
//
// Порядок: GET (узнать subject) → SRem индекса → DEL сессии. Если сессии нет,
// выполняется только DEL. SRem и DEL выполняются независимо: удаление сессии
// не должно зависеть от чистки индекса, поэтому при сбое SRem сессия всё равно
// удаляется, а обе ошибки возвращаются (errors.Is видит каждую из них).
// Сбой SRem оставляет безвредный «хвост» в индексе — его уберёт повторная
// чистка; сбой DEL оставляет живую сессию без индекса, и тогда Delete нужно
// повторить по id.
func (s *Store) Delete(ctx context.Context, id string) error {
	subject, known, err := s.subjectOf(ctx, id)
	if err != nil {
		return fmt.Errorf("auth/storeredis: delete %q: %w", id, err)
	}

	var errs []error
	if known {
		index := s.subjectKey(subject)
		if err := s.client.SRem(ctx, index, id).Err(); err != nil {
			errs = append(errs, fmt.Errorf("%w (srem %q: %w)", ErrIndex, index, err))
		}
	}
	if err := s.client.Del(ctx, s.key(id)).Err(); err != nil {
		errs = append(errs, fmt.Errorf("del %q: %w", s.key(id), err))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("auth/storeredis: delete %q: %w", id, err)
	}
	return nil
}

// DeleteBySubject удаляет все сессии субъекта: SMembers по индексу, затем
// один DEL на все ключи сессий и DEL самого индекса. Пустой индекс — no-op.
//
// Операция неатомарна: сессия, записанная параллельно, может пережить вызов
// (её id не попал в снимок SMembers). Если DEL сессий не прошёл, индекс
// сохраняется, чтобы повторный вызов снова нашёл их; если не прошёл только
// DEL индекса, в нём остаются «хвосты» на уже удалённые ключи — повторный
// вызов их снимет.
func (s *Store) DeleteBySubject(ctx context.Context, subject string) error {
	index := s.subjectKey(subject)
	ids, err := s.client.SMembers(ctx, index).Result()
	if err != nil {
		return fmt.Errorf("auth/storeredis: delete subject %q: smembers %q: %w", subject, index, err)
	}
	if len(ids) == 0 {
		return nil
	}

	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		keys = append(keys, s.key(id))
	}
	if err := s.client.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("auth/storeredis: delete subject %q: del %d session(s): %w", subject, len(keys), err)
	}
	if err := s.client.Del(ctx, index).Err(); err != nil {
		return fmt.Errorf("auth/storeredis: delete subject %q: %w (del index %q: %w)", subject, ErrIndex, index, err)
	}
	return nil
}

func init() {
	auth.RegisterStore("redis", newFromSection)
}

// newFromSection создаёт Redis-store по секции flecta.auth.
//
// Транспорт проверяется до сети: TLS из вложенной секции redis.tls либо
// loopback-адрес; plaintext вне loopback допускается только при явном
// redis.tls.allow_insecure.
func newFromSection(cfg *auth.Section) (auth.Store, error) {
	rc := &auth.RedisSection{Addr: DefaultAddr, Prefix: DefaultPrefix, TTL: DefaultTTL}
	if cfg != nil && cfg.Store != nil && cfg.Store.Redis != nil {
		rc = cfg.Store.Redis
	}

	opts, err := optionsFromSection(rc)
	if err != nil {
		return nil, err
	}
	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("auth/storeredis: ping %s: %w", opts.Addr, err)
	}

	s := New(client, WithPrefix(rc.Prefix), WithTTL(rc.TTL))
	s.ownedClient = client
	return s, nil
}
