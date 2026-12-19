// Package cache — кэширование для flecta: TTL, GetOrLoad с singleflight,
// пространства версий для инвалидации, наблюдатели (метрики) и
// распределённая блокировка от cache stampede (LockedGetOrLoad).
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"
)

// DefaultTTL — TTL по умолчанию, если передан 0.
const DefaultTTL = 5 * time.Minute

// Cache — базовый интерфейс хранилища.
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error

	// Version возвращает текущую версию тега (0 — ещё не было).
	Version(ctx context.Context, tag string) (uint64, error)
	// Bump увеличивает версии тегов: старые ключи перестают читаться.
	Bump(ctx context.Context, tags ...string) error
}

// Key собирает ключ из namespace и частей (через ":").
func Key(namespace string, parts ...string) string {
	if len(parts) == 0 {
		return namespace
	}
	return namespace + ":" + strings.Join(parts, ":")
}

// HashKey — стабильный ключ для произвольного запроса и аргументов.
// Аргументы сериализуются JSON (ключи map сортируются), поэтому один и тот
// же запрос даёт один и тот же ключ.
func HashKey(namespace, query string, args ...any) string {
	payload, err := jsonv2.Marshal(args, jsonv2.Deterministic(true))
	if err != nil {
		payload = []byte(fmt.Sprintf("%v", args))
	}
	sum := sha256.Sum256(append([]byte(query), payload...))
	return namespace + ":" + hex.EncodeToString(sum[:])
}

// NamespaceOf возвращает namespace из ключа (часть до первого ":").
func NamespaceOf(key string) string {
	if i := strings.IndexByte(key, ':'); i >= 0 {
		return key[:i]
	}
	return key
}

// GetJSON читает и декодирует значение.
func GetJSON[T any](ctx context.Context, c Cache, key string) (T, bool, error) {
	var zero T
	raw, ok, err := c.Get(ctx, key)
	if err != nil || !ok {
		return zero, false, err
	}
	var v T
	if err := jsonv2.Unmarshal(raw, &v); err != nil {
		return zero, false, err
	}
	return v, true, nil
}

// SetJSON кодирует и записывает значение.
func SetJSON[T any](ctx context.Context, c Cache, key string, v T, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	raw, err := jsonv2.Marshal(v)
	if err != nil {
		return err
	}
	return c.Set(ctx, key, raw, ttl)
}

// VersionedKey добавляет в ключ версии тегов: "users:v42:by_id:1".
func VersionedKey(ctx context.Context, c Cache, tags []string, key string) (string, error) {
	if len(tags) == 0 {
		return key, nil
	}
	var b strings.Builder
	for _, tag := range tags {
		v, err := c.Version(ctx, tag)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s:v%d:", tag, v)
	}
	b.WriteString(key)
	return b.String(), nil
}

// DefaultLoadTimeout — максимальное время выполнения load в GetOrLoad
// после отвязки от отмены первого вызывающего.
const DefaultLoadTimeout = 30 * time.Second

// GetOrLoad возвращает значение из кэша или загружает его.
//
// Параллельные промахи по одному ключу в рамках процесса дедуплицируются
// (singleflight): load вызывается один раз. Отмена контекста первого
// вызывающего не прерывает загрузку для остальных ожидающих.
func GetOrLoad[T any](ctx context.Context, c Cache, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	if v, ok, err := GetJSON[T](ctx, c, key); err == nil && ok {
		return v, nil
	}

	v, err := flight.DoContext(ctx, loadKey[T](c, key), func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultLoadTimeout)
		defer cancel()

		start := time.Now()
		loaded, err := load(loadCtx)
		Notify(loadCtx, Event{
			Op:        "load",
			Namespace: NamespaceOf(key),
			Key:       key,
			Duration:  time.Since(start),
			Err:       err,
		})
		if err != nil {
			return nil, err
		}
		// кэш best-effort: ошибка записи не ломает чтение
		_ = SetJSON(loadCtx, c, key, loaded, ttl)
		return loaded, nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	typed, ok := v.(T)
	if !ok {
		var zero T
		return zero, errors.New("cache: type mismatch in GetOrLoad")
	}
	return typed, nil
}
