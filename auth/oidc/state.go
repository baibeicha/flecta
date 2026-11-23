package oidc

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	// StateTTL — сколько живёт серверная запись незавершённой login-попытки:
	// окно, в которое провайдер должен вернуть браузер на callback.
	StateTTL = 10 * time.Minute

	// maxStateEntries — предел числа одновременных login-попыток в
	// MemoryStateStore (защита от неограниченного роста памяти).
	maxStateEntries = 4096
)

// ErrStateNotFound — записи state нет, она истекла или уже использована.
//
// Take обязан удалять запись, поэтому повторный callback с той же cookie
// получает эту ошибку: state одноразовый на сервере, а не только в браузере.
var ErrStateNotFound = errors.New("oidc: state is not found, expired or already used")

// State — серверная запись login-попытки. В cookie уходит только её
// идентификатор: nonce и PKCE code_verifier не покидают сервер, поэтому
// подделанная cookie не даёт завершить вход.
type State struct {
	// Nonce — nonce из authorization request (сверяется с ID-токеном).
	Nonce string
	// Verifier — PKCE code_verifier (S256).
	Verifier string
	// CreatedAt — момент создания записи; TTL проверяется дважды — хранилищем и
	// callback'ом (защита в глубину при внешнем StateStore).
	CreatedAt time.Time
}

// StateStore хранит state login-попыток. Take одноразовый: запись удаляется, а
// повторный вызов для того же id возвращает ErrStateNotFound. Реализация должна
// быть потокобезопасной; Redis-драйвер подключается приложением.
type StateStore interface {
	Put(ctx context.Context, id string, st State, ttl time.Duration) error
	Take(ctx context.Context, id string) (State, error)
}

// memoryStateEntry — запись MemoryStateStore с моментом истечения.
type memoryStateEntry struct {
	state   State
	expires time.Time
}

// MemoryStateStore — процессный StateStore. Подходит для одного инстанса: в
// HA-конфигурации нужен общий StateStore (Redis и т.п.), иначе callback,
// пришедший на другую реплику, не найдёт запись.
type MemoryStateStore struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]memoryStateEntry
}

// NewMemoryStateStore создаёт процессное хранилище state.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{now: time.Now, m: make(map[string]memoryStateEntry)}
}

// Put сохраняет запись на ttl. Неположительный ttl заменяется на StateTTL.
func (s *MemoryStateStore) Put(_ context.Context, id string, st State, ttl time.Duration) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("oidc: empty state id")
	}
	if ttl <= 0 {
		ttl = StateTTL
	}
	now := s.clock()
	if st.CreatedAt.IsZero() {
		st.CreatedAt = now
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]memoryStateEntry)
	}
	s.purgeLocked(now)
	if len(s.m) >= maxStateEntries {
		return errors.New("oidc: too many pending login attempts")
	}
	s.m[id] = memoryStateEntry{state: st, expires: now.Add(ttl)}
	return nil
}

// Take атомарно удаляет запись и возвращает её. Истёкшая запись удаляется и
// считается отсутствующей.
func (s *MemoryStateStore) Take(_ context.Context, id string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.m[id]
	if !ok {
		return State{}, ErrStateNotFound
	}
	delete(s.m, id)
	if !s.clock().Before(entry.expires) {
		return State{}, ErrStateNotFound
	}
	return entry.state, nil
}

// purgeLocked удаляет истёкшие записи; вызывается под mu.
func (s *MemoryStateStore) purgeLocked(now time.Time) {
	for id, entry := range s.m {
		if !now.Before(entry.expires) {
			delete(s.m, id)
		}
	}
}

// clock возвращает текущее время с учётом тестовой подмены.
func (s *MemoryStateStore) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}
