package storeredis

import (
	"context"
	"fmt"
	"time"

	"github.com/baibeicha/flecta/auth"
	"github.com/redis/go-redis/v9"
)

const (
	// DefaultRevokedPrefix — префикс ключей отозванных jti.
	DefaultRevokedPrefix = "flecta:auth:revoked:"
)

// RevokerClient — минимальная часть go-redis, нужная Revoker.
type RevokerClient interface {
	Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
	Exists(ctx context.Context, keys ...string) *redis.IntCmd
}

var _ RevokerClient = (*redis.Client)(nil)

// RevokerOption настраивает Revoker.
type RevokerOption func(*Revoker)

// WithRevokerPrefix задаёт префикс ключей (по умолчанию DefaultRevokedPrefix).
// Пустая строка означает ключи без префикса.
func WithRevokerPrefix(p string) RevokerOption {
	return func(r *Revoker) { r.prefix = p }
}

// Revoker — общий для нескольких инстансов denylist отозванных jti
// (logout и ротация refresh-токенов). Реализует auth.Revoker.
type Revoker struct {
	client RevokerClient
	prefix string
}

// NewRevoker создаёт Redis-Revoker. client обязателен.
func NewRevoker(client RevokerClient, opts ...RevokerOption) *Revoker {
	r := &Revoker{client: client, prefix: DefaultRevokedPrefix}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

var _ auth.Revoker = (*Revoker)(nil)

// Revoke помечает jti отозванным до until. Уже истёкшие jti удаляются,
// чтобы не держать мусор в Redis.
func (r *Revoker) Revoke(ctx context.Context, jti string, until time.Time) error {
	if r == nil || r.client == nil {
		return fmt.Errorf("auth/storeredis: revoker is not configured")
	}
	if jti == "" {
		return nil
	}
	key := r.prefix + jti
	ttl := time.Until(until)
	if ttl <= 0 {
		return r.client.Del(ctx, key).Err()
	}
	return r.client.Set(ctx, key, "1", ttl).Err()
}

// Revoked сообщает, отозван ли jti.
func (r *Revoker) Revoked(ctx context.Context, jti string) (bool, error) {
	if r == nil || r.client == nil {
		return false, fmt.Errorf("auth/storeredis: revoker is not configured")
	}
	if jti == "" {
		return false, nil
	}
	n, err := r.client.Exists(ctx, r.prefix+jti).Result()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
