package oidc

import (
	"testing"
	"time"
)

// TestIntrospectionCacheTTL проверяет O-08: положительный ответ живёт 30
// секунд, отрицательный — 5 секунд, кэш отдаёт копию claims.
func TestIntrospectionCacheTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newIntrospectionCache()
	c.now = func() time.Time { return now }

	c.store("token-a", claimMap{"sub": "bob"}, true, introspectionCacheTTL)
	claims, active, found := c.lookup("token-a")
	if !found || !active {
		t.Fatalf("lookup: found=%v active=%v", found, active)
	}
	if claims["sub"] != "bob" {
		t.Fatalf("claims: %v", claims)
	}

	// Вызывающий код не должен портить кэш.
	claims["sub"] = "mallory"
	if got, _, _ := c.lookup("token-a"); got["sub"] != "bob" {
		t.Fatalf("cache claims were mutated: %v", got)
	}

	// До истечения TTL запись видна, после — нет.
	now = now.Add(introspectionCacheTTL - time.Second)
	if _, _, found := c.lookup("token-a"); !found {
		t.Fatal("entry must be alive before ttl")
	}
	now = now.Add(time.Second)
	if _, _, found := c.lookup("token-a"); found {
		t.Fatal("entry must expire after ttl")
	}

	// Negative-cache живёт introspectionNegativeTTL.
	c.store("token-b", nil, false, introspectionNegativeTTL)
	if _, active, found := c.lookup("token-b"); !found || active {
		t.Fatalf("negative lookup: found=%v active=%v", found, active)
	}
	now = now.Add(introspectionNegativeTTL - time.Second)
	if _, _, found := c.lookup("token-b"); !found {
		t.Fatal("negative entry must be alive before ttl")
	}
	now = now.Add(time.Second)
	if _, _, found := c.lookup("token-b"); found {
		t.Fatal("negative entry must expire after ttl")
	}
}

// TestIntrospectionCacheNoStore проверяет, что неположительный ttl (токен
// истекает раньше TTL кэша) не кэшируется.
func TestIntrospectionCacheNoStore(t *testing.T) {
	c := newIntrospectionCache()
	c.store("token", claimMap{"sub": "bob"}, true, 0)
	if _, _, found := c.lookup("token"); found {
		t.Fatal("entry with zero ttl must not be cached")
	}
	c.store("", claimMap{}, true, introspectionCacheTTL)
	if _, _, found := c.lookup(""); found {
		t.Fatal("empty token must not be cached")
	}
}

// TestIntrospectionCacheBounded проверяет, что размер кэша ограничен.
func TestIntrospectionCacheBounded(t *testing.T) {
	c := newIntrospectionCache()
	for i := 0; i < maxIntrospectionEntries*2; i++ {
		c.store(string(rune('a'+i%26))+time.Duration(i).String(), claimMap{}, true, introspectionCacheTTL)
	}
	c.mu.Lock()
	size := len(c.entries)
	c.mu.Unlock()
	if size > maxIntrospectionEntries {
		t.Fatalf("cache size %d exceeds limit %d", size, maxIntrospectionEntries)
	}
}
