package oidc

import (
	"sync"
	"time"
)

const (
	// logoutReplayTTL — сколько помнится jti принятого logout_token. Окно
	// свежести самого токена — logoutTokenMaxAge (5 минут), поэтому 10 минут
	// покрывают его с запасом.
	logoutReplayTTL = 10 * time.Minute

	// maxLogoutJTI — предел длины jti: значение приходит извне, и без предела
	// ключи кэша раздували бы память.
	maxLogoutJTI = 256

	// maxLogoutReplayEntries — предел числа запомненных jti.
	maxLogoutReplayEntries = 8192
)

// logoutReplay — процессный кэш jti уже принятых logout_token'ов
// (защита от replay). В HA-конфигурации нужен общий кэш, иначе токен можно
// переиграть на другой реплике.
type logoutReplay struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[string]time.Time
}

// newLogoutReplay создаёт пустой replay-кэш.
func newLogoutReplay() *logoutReplay {
	return &logoutReplay{now: time.Now, seen: make(map[string]time.Time)}
}

// Remember атомарно проверяет jti и запоминает его на logoutReplayTTL.
// Возвращает false, если токен с таким jti уже принимался (или кэш переполнен
// живыми записями — fail-closed).
func (r *logoutReplay) Remember(jti string) bool {
	if r == nil || jti == "" {
		return false
	}
	now := r.clock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]time.Time)
	}
	if expires, ok := r.seen[jti]; ok && now.Before(expires) {
		return false
	}
	if len(r.seen) >= maxLogoutReplayEntries {
		r.purgeLocked(now)
		if len(r.seen) >= maxLogoutReplayEntries {
			return false
		}
	}
	r.seen[jti] = now.Add(logoutReplayTTL)
	return true
}

// purgeLocked удаляет истёкшие записи; вызывается под mu.
func (r *logoutReplay) purgeLocked(now time.Time) {
	for jti, expires := range r.seen {
		if !now.Before(expires) {
			delete(r.seen, jti)
		}
	}
}

// clock возвращает текущее время с учётом тестовой подмены.
func (r *logoutReplay) clock() time.Time {
	if r.now == nil {
		return time.Now()
	}
	return r.now()
}
