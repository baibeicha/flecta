package oidc

import (
	"sync"
	"time"
)

const (
	// introspectionCacheTTL — сколько кэшируется положительный ответ
	// introspection. Небольшой TTL снимает амплификацию: легитимный трафик
	// перестаёт бить в IdP на каждый запрос, но отзыв токена виден почти сразу.
	introspectionCacheTTL = 30 * time.Second

	// introspectionNegativeTTL — сколько кэшируется ответ active=false.
	// Короче положительного: так неактивный токен не долбит IdP, но и
	// «отлежавшийся» отказ не мешает токену стать активным.
	introspectionNegativeTTL = 5 * time.Second

	// maxIntrospectionEntries — предел размера кэша (защита от роста памяти при
	// потоке произвольных токенов).
	maxIntrospectionEntries = 4096
)

// introspectionEntry — закэшированный результат introspection.
type introspectionEntry struct {
	claims  claimMap
	active  bool
	expires time.Time
}

// introspectionCache — «токен → claims» с TTL и negative-cache.
type introspectionCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]introspectionEntry
}

// newIntrospectionCache создаёт пустой кэш.
func newIntrospectionCache() *introspectionCache {
	return &introspectionCache{now: time.Now, entries: make(map[string]introspectionEntry)}
}

// lookup возвращает закэшированный результат.
//
// found — запись есть и не истекла; active=false означает отрицательный ответ.
// Возвращённая карта — копия: вызывающий код может её менять (например,
// положить в Principal.Extra), не портя кэш.
func (c *introspectionCache) lookup(token string) (claims claimMap, active, found bool) {
	if c == nil || token == "" {
		return nil, false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[token]
	if !ok {
		return nil, false, false
	}
	if !c.clock().Before(entry.expires) {
		delete(c.entries, token)
		return nil, false, false
	}
	if !entry.active {
		return nil, false, true
	}
	return cloneClaims(entry.claims), true, true
}

// store кладёт результат в кэш на ttl. Неположительный ttl означает «не
// кэшировать» (например, токен истекает раньше TTL).
func (c *introspectionCache) store(token string, claims claimMap, active bool, ttl time.Duration) {
	if c == nil || token == "" || ttl <= 0 {
		return
	}
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxIntrospectionEntries {
		c.purgeLocked(now)
		if len(c.entries) >= maxIntrospectionEntries {
			// Все записи живые: сбрасываем кэш целиком. Потеря ограничена —
			// записи всё равно не живут дольше минуты.
			clear(c.entries)
		}
	}
	var stored claimMap
	if active {
		stored = cloneClaims(claims)
	}
	c.entries[token] = introspectionEntry{claims: stored, active: active, expires: now.Add(ttl)}
}

// purgeLocked удаляет истёкшие записи; вызывается под mu.
func (c *introspectionCache) purgeLocked(now time.Time) {
	for token, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, token)
		}
	}
}

// clock возвращает текущее время с учётом тестовой подмены.
func (c *introspectionCache) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

// cloneClaims делает поверхностную копию claims (nil → nil).
func cloneClaims(claims claimMap) claimMap {
	if claims == nil {
		return nil
	}
	out := make(claimMap, len(claims))
	for k, v := range claims {
		out[k] = v
	}
	return out
}
