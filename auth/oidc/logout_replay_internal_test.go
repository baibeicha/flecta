package oidc

import (
	"testing"
	"time"
)

// TestLogoutReplayTTL проверяет O-05: jti помнится logoutReplayTTL (10 минут),
// повтор внутри окна отклоняется, после окна — снова принимается.
func TestLogoutReplayTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	r := newLogoutReplay()
	r.now = func() time.Time { return now }

	if !r.Remember("jti-1") {
		t.Fatal("first jti must be accepted")
	}
	if r.Remember("jti-1") {
		t.Fatal("replayed jti must be rejected")
	}
	if r.Remember("") {
		t.Fatal("empty jti must be rejected")
	}

	now = now.Add(logoutReplayTTL - time.Second)
	if r.Remember("jti-1") {
		t.Fatal("jti must be remembered for the whole ttl")
	}

	now = now.Add(time.Second)
	if !r.Remember("jti-1") {
		t.Fatal("jti must be forgotten after ttl")
	}
}

// TestLogoutReplayBounded проверяет, что кэш не растёт без предела: при
// переполнении живых записей Remember отвечает отказом (fail-closed).
func TestLogoutReplayBounded(t *testing.T) {
	r := newLogoutReplay()
	for i := 0; i < maxLogoutReplayEntries; i++ {
		if !r.Remember("jti-" + time.Duration(i).String()) {
			t.Fatalf("jti %d must be accepted", i)
		}
	}
	if r.Remember("jti-overflow") {
		t.Fatal("overflowing jti must be rejected")
	}
	r.mu.Lock()
	size := len(r.seen)
	r.mu.Unlock()
	if size > maxLogoutReplayEntries {
		t.Fatalf("replay cache size %d exceeds limit %d", size, maxLogoutReplayEntries)
	}
}
