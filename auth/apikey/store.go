package apikey

import (
	"context"
	"errors"
	"maps"
	"sort"
	"sync"
)

// MemoryStore — потокобезопасное in-memory хранилище ключей.
//
// Подходит для одного инстанса и тестов. Ключи (включая отозванные и
// истёкшие) живут до перезапуска процесса; для HA нужно внешнее хранилище
// с общей базой.
type MemoryStore struct {
	mu sync.RWMutex
	m  map[string]Key
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore создаёт пустое in-memory хранилище.
func NewMemoryStore() Store {
	return &MemoryStore{m: make(map[string]Key)}
}

// Create сохраняет копию ключа. Если Hash не заполнен, а secret задан, хэш
// вычисляется: так ключ остаётся пригодным для проверки. Секрет нигде не
// сохраняется.
func (s *MemoryStore) Create(_ context.Context, k *Key, secret string) error {
	if s == nil {
		return errors.New("apikey: nil memory store")
	}
	if k == nil || k.ID == "" {
		return errors.New("apikey: key id is required")
	}

	stored := cloneKey(k)
	if stored.Hash == "" && secret != "" {
		stored.Hash = hashSecret(secret)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[k.ID]; ok {
		return ErrExists
	}
	s.m[stored.ID] = *stored
	return nil
}

// GetByID возвращает копию ключа. ErrNotFound — ключа нет.
func (s *MemoryStore) GetByID(_ context.Context, id string) (*Key, error) {
	if s == nil {
		return nil, errors.New("apikey: nil memory store")
	}
	s.mu.RLock()
	k, ok := s.m[id]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return cloneKey(&k), nil
}

// Revoke помечает ключ отозванным. Повторный отзыв идемпотентен;
// ErrNotFound — ключа нет.
func (s *MemoryStore) Revoke(_ context.Context, id string) error {
	if s == nil {
		return errors.New("apikey: nil memory store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.m[id]
	if !ok {
		return ErrNotFound
	}
	k.Revoked = true
	s.m[id] = k
	return nil
}

// List возвращает копии всех ключей, включая отозванные и истёкшие.
// Порядок детерминирован: CreatedAt, затем ID.
func (s *MemoryStore) List(_ context.Context) ([]*Key, error) {
	if s == nil {
		return nil, errors.New("apikey: nil memory store")
	}
	s.mu.RLock()
	out := make([]*Key, 0, len(s.m))
	for id := range s.m {
		k := s.m[id]
		out = append(out, cloneKey(&k))
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// cloneKey копирует ключ вместе со срезами, чтобы вызывающий не мог
// изменить сохранённое состояние.
func cloneKey(k *Key) *Key {
	if k == nil {
		return nil
	}
	c := *k
	c.Roles = append([]string(nil), k.Roles...)
	c.Scopes = append([]string(nil), k.Scopes...)
	c.Metadata = maps.Clone(k.Metadata)
	return &c
}
