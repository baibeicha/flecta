package github

import (
	"context"
	"sync"
	"time"
)

// State — серверная запись OAuth-state: CSRF-state и PKCE verifier.
// В cookie едет только идентификатор записи.
type State struct {
	State     string
	Verifier  string
	ExpiresAt time.Time
}

// StateStore — одноразовое хранилище state. Take обязан атомарно удалить
// запись: повторный callback с тем же state должен получить miss.
type StateStore interface {
	Put(ctx context.Context, id string, st State) error
	Take(ctx context.Context, id string) (State, bool, error)
}

const (
	// stateStoreMaxEntries — верхняя граница in-memory state-записей.
	stateStoreMaxEntries = 10000
)

// MemoryStateStore — in-memory StateStore для одного инстанса.
type MemoryStateStore struct {
	mu  sync.Mutex
	m   map[string]State
	now func() time.Time
}

// NewMemoryStateStore создаёт in-memory хранилище state.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{m: make(map[string]State), now: time.Now}
}

// Put сохраняет state по id; просроченные записи вычищаются лениво.
func (s *MemoryStateStore) Put(_ context.Context, id string, st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]State)
	}
	now := s.now()
	if len(s.m) >= stateStoreMaxEntries {
		for k, v := range s.m {
			if !now.Before(v.ExpiresAt) {
				delete(s.m, k)
			}
		}
		if len(s.m) >= stateStoreMaxEntries {
			// Всё ещё полон — удаляем произвольную запись, чтобы не расти
			// без границ при потоке login-запросов.
			for k := range s.m {
				delete(s.m, k)
				break
			}
		}
	}
	s.m[id] = st
	return nil
}

// Take атомарно забирает и удаляет state. Просроченная запись — miss.
func (s *MemoryStateStore) Take(_ context.Context, id string) (State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[id]
	if !ok {
		return State{}, false, nil
	}
	delete(s.m, id)
	if !s.now().Before(st.ExpiresAt) {
		return State{}, false, nil
	}
	return st, true, nil
}
